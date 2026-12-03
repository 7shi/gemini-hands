// Package runtime holds workspace checks, session claims, and background commands.
package runtime

import (
	"os"
	"sync"
	"time"

	"github.com/luckfu/gemini-hands/native/internal/guard"
	"github.com/luckfu/gemini-hands/native/internal/toolerr"
)

const sessionIdle = 2 * time.Hour

// Runtime is the process-wide tool state for one workspace.
type Runtime struct {
	HoldMs    int
	Workspace string

	mu             sync.Mutex
	sessions       map[string]*Session
	locks          map[string]*sync.Mutex
	requireWeb     bool
	approvalURL    string
	sandboxEnabled bool
	sandboxHome    string
	sandboxRO      []string
	activity       []Activity
	approvals      map[string]Approval
	closers        []func()
	auditPath      string
	auditFileMu    sync.Mutex
}

// Session is one MCP client. A path it writes is claimed against other sessions.
type Session struct {
	ID       string
	tasks    map[string]*Task
	notices  []notice
	claims   map[string]struct{}
	step     int
	lastSeen time.Time
}

type notice struct {
	taskID string
	text   string
}

// New returns a runtime for workspace. holdMs is how long a non-daemon command may block.
func New(holdMs int, workspace string) *Runtime {
	if holdMs <= 0 {
		holdMs = 45_000
	}
	return &Runtime{
		HoldMs:         holdMs,
		Workspace:      workspace,
		sessions:       make(map[string]*Session),
		locks:          make(map[string]*sync.Mutex),
		sandboxEnabled: sandboxAvailable(),
	}
}

// SandboxActive reports whether OS-level command sandboxing (e.g. macOS Seatbelt) is enabled.
func (rt *Runtime) SandboxActive() bool {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	return rt.sandboxEnabled
}

// SetSandbox enables or disables OS-level command sandboxing when supported on this platform.
func (rt *Runtime) SetSandbox(enabled bool) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	rt.sandboxEnabled = enabled && sandboxAvailable()
}

// SandboxMode returns the active sandbox backend name ("seatbelt" or "none").
func (rt *Runtime) SandboxMode() string {
	if rt.SandboxActive() {
		return sandboxName()
	}
	return "none"
}

func (rt *Runtime) auditDeniedPaths() []string {
	rt.mu.Lock()
	p := rt.auditPath
	rt.mu.Unlock()
	if p == "" {
		return nil
	}
	return []string{p, p + ".1"}
}

// SetSandboxReadOnly replaces the list of extra host paths mounted or allowed read-only inside the sandbox.
func (rt *Runtime) SetSandboxReadOnly(paths []string) {
	norm := normalizeReadOnlyPaths(paths)
	rt.mu.Lock()
	defer rt.mu.Unlock()
	rt.sandboxRO = norm
}

// SandboxReadOnly returns a copy of extra read-only host paths configured for the sandbox.
func (rt *Runtime) SandboxReadOnly() []string {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	out := make([]string, len(rt.sandboxRO))
	copy(out, rt.sandboxRO)
	return out
}

// SandboxHome lazily creates and returns the isolated writable virtual $HOME for sandboxed commands.
// Returns "" when sandboxing is inactive.
func (rt *Runtime) SandboxHome() string {
	rt.mu.Lock()
	if !rt.sandboxEnabled {
		rt.mu.Unlock()
		return ""
	}
	if rt.sandboxHome != "" {
		existing := rt.sandboxHome
		rt.mu.Unlock()
		return existing
	}
	rt.mu.Unlock()

	realHome, _ := os.UserHomeDir()
	created, err := prepareSandboxHome(realHome)
	if err != nil {
		return ""
	}
	rt.mu.Lock()
	defer rt.mu.Unlock()
	if !rt.sandboxEnabled {
		_ = os.RemoveAll(created)
		return ""
	}
	if rt.sandboxHome == "" {
		rt.sandboxHome = created
		return created
	}
	_ = os.RemoveAll(created)
	return rt.sandboxHome
}

// OnClose registers a callback invoked when KillAll shuts down the runtime.
func (rt *Runtime) OnClose(fn func()) {
	if fn == nil {
		return
	}
	rt.mu.Lock()
	defer rt.mu.Unlock()
	rt.closers = append(rt.closers, fn)
}

// Root is the canonical workspace directory file tools are confined to.
func (rt *Runtime) Root() string {
	return Canonical(rt.Workspace)
}

// Session returns the session, creating it if needed.
func (rt *Runtime) Session(id string) *Session {
	if id == "" {
		id = "stateless"
	}
	now := time.Now()
	rt.mu.Lock()
	defer rt.mu.Unlock()
	rt.dropIdle(now, id)
	found := rt.sessions[id]
	if found == nil {
		found = &Session{
			ID:     id,
			tasks:  make(map[string]*Task),
			claims: make(map[string]struct{}),
		}
		rt.sessions[id] = found
	}
	found.lastSeen = now
	return found
}

func (rt *Runtime) dropIdle(now time.Time, keep string) {
	for id, session := range rt.sessions {
		if id == keep || session.busy() {
			continue
		}
		if now.Sub(session.lastSeen) > sessionIdle {
			delete(rt.sessions, id)
		}
	}
}

func (s *Session) busy() bool {
	for _, task := range s.tasks {
		task.mu.Lock()
		running := task.Status == "RUNNING"
		task.mu.Unlock()
		if running {
			return true
		}
	}
	return false
}

// Allowed reports whether path is inside the workspace and not sensitive.
func (rt *Runtime) Allowed(path string) bool {
	_, err := rt.EnsureAllowed(path)
	return err == nil
}

// EnsureAllowed returns the canonical path or a tool error.
func (rt *Runtime) EnsureAllowed(path string) (string, error) {
	cleaned := Canonical(path)
	if guard.IsSensitive(cleaned) || guard.IsSensitive(path) {
		return "", toolerr.Newf("Access to sensitive path %s is denied", path)
	}
	root := rt.Root()
	if cleaned != root && !Within(cleaned, root) {
		return "", toolerr.Newf("Path %s is outside the configured workspace (%s)", path, root)
	}
	return cleaned, nil
}

// WithPath runs fn while holding the lock for a canonical path.
func (rt *Runtime) WithPath(path string, fn func() error) error {
	rt.mu.Lock()
	lk := rt.locks[path]
	if lk == nil {
		lk = &sync.Mutex{}
		rt.locks[path] = lk
	}
	rt.mu.Unlock()
	lk.Lock()
	defer lk.Unlock()
	return fn()
}

// EnsureClaim records path for this session, or refuses it when another session owns it or a parent or child.
func (rt *Runtime) EnsureClaim(session *Session, path string) error {
	target := Canonical(path)
	rt.mu.Lock()
	defer rt.mu.Unlock()
	for _, other := range rt.sessions {
		if other.ID == session.ID {
			continue
		}
		for claimed := range other.claims {
			if target == claimed || Within(target, claimed) || Within(claimed, target) {
				return toolerr.Newf(
					"%s is claimed by another Gemini session (%s). Work in a different directory, or wait until that session finishes.",
					path, other.ID,
				)
			}
		}
	}
	session.claims[target] = struct{}{}
	return nil
}

// NextStep returns the next per-session task number.
func (rt *Runtime) NextStep(session *Session) int {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	session.step++
	return session.step
}

// TakeNotices returns pending background-task notices once.
// A notice for skipTask is dropped because the caller is already returning that task.
func (rt *Runtime) TakeNotices(sessionID, skipTask string) string {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	session := rt.sessions[sessionID]
	if session == nil || len(session.notices) == 0 {
		return ""
	}
	var lines []string
	for _, item := range session.notices {
		if item.taskID == skipTask {
			continue
		}
		lines = append(lines, item.text)
	}
	session.notices = nil
	if len(lines) == 0 {
		return ""
	}
	return "\n\n" + joinNotices(lines)
}

func (rt *Runtime) addNotice(sessionID, taskID, text string) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	session := rt.sessions[sessionID]
	if session == nil {
		return
	}
	session.notices = append(session.notices, notice{taskID: taskID, text: text})
}

func joinNotices(lines []string) string {
	out := lines[0]
	for _, line := range lines[1:] {
		out += "\n\n" + line
	}
	return out
}
