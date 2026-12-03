package codemode

import (
	"bufio"
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/luckfu/gemini-hands/native/internal/runtime"
	"github.com/luckfu/gemini-hands/native/internal/toolerr"
)

// Invoke runs a tool for the worker. It is injected so this package does not import tools.
type Invoke func(sessionID, name string, args map[string]any) (string, error)

const (
	maxCalls          = 64
	maxRunning        = 6
	maxSeconds        = 120
	maxDoneExecutions = 32
	maxLogs           = 200
	maxLogChars       = 2000
	maxLogTotalBytes  = 8 * 1024
	maxResultBytes    = 24 * 1024
	maxErrorBytes     = 4 * 1024
	maxStderrBytes    = 4096
	workerFlag        = "--gemini-hands-code-worker"
)

// WorkerFlag is the argv switch for the isolated worker process.
func WorkerFlag() string { return workerFlag }

// IsWorker reports whether this process is the isolated worker.
func IsWorker(args []string) bool { return len(args) > 0 && args[0] == workerFlag }

// Manager tracks execute snippets for one server.
type Manager struct {
	mu      sync.Mutex
	items   map[string]*execution
	seq     uint64
	timeout time.Duration
}

// NewManager returns an empty execution table.
func NewManager() *Manager {
	return &Manager{
		items:   map[string]*execution{},
		timeout: maxSeconds * time.Second,
	}
}

type execution struct {
	id, session string
	seq         uint64

	mu            sync.Mutex
	status        string
	result        any
	errText       string
	logs          []string
	logBytes      int
	logsTruncated bool
	calls         int
	done          chan struct{}
	cmd           *exec.Cmd
	once          sync.Once
}

// Start validates code, launches the worker, and waits up to yieldMs.
func (m *Manager) Start(rt *runtime.Runtime, sessionID, code string, yieldMs int, invoke Invoke) (string, error) {
	if strings.TrimSpace(code) == "" {
		return "", toolerr.New("execute requires code")
	}
	m.mu.Lock()
	m.pruneFinishedLocked()
	running := 0
	for _, item := range m.items {
		item.mu.Lock()
		isRunning := item.status == "running"
		item.mu.Unlock()
		if isRunning {
			running++
		}
	}
	if running >= maxRunning {
		m.mu.Unlock()
		return "", toolerr.Newf("Already running %d scripts. Poll or cancel one first.", maxRunning)
	}
	id := newID()
	if err := Validate(code); err != nil {
		m.seq++
		m.items[id] = &execution{id: id, session: sessionID, seq: m.seq, status: "failed", errText: err.Error(), done: closed()}
		m.mu.Unlock()
		return snapshot(id, "failed", false, nil, err.Error(), nil, false), nil
	}
	m.mu.Unlock()

	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	cmd := exec.Command(exe, workerFlag)
	cmd.Env = workerEnv()
	setWorkerAttr(cmd)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return "", err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return "", err
	}
	stderrBuf := newCappedBuffer(maxStderrBytes)
	cmd.Stderr = stderrBuf
	if err := cmd.Start(); err != nil {
		return "", err
	}

	m.mu.Lock()
	m.seq++
	item := &execution{
		id:      id,
		session: sessionID,
		seq:     m.seq,
		status:  "running",
		done:    make(chan struct{}),
		cmd:     cmd,
	}
	m.items[id] = item
	timeout := m.timeout
	if timeout <= 0 {
		timeout = maxSeconds * time.Second
	}
	m.mu.Unlock()

	toolTimeoutMs := 60_000
	if rt != nil && rt.HoldMs+15_000 > toolTimeoutMs {
		toolTimeoutMs = rt.HoldMs + 15_000
	}
	sandboxed := rt != nil && rt.SandboxActive()
	go m.pump(item, code, timeout, toolTimeoutMs, sandboxed, stdin, stdout, stderrBuf, invoke)
	return waitSnap(item, yieldMs), nil
}

// Poll waits on an execution that belongs to the session.
func (m *Manager) Poll(sessionID, id string, yieldMs int) (string, error) {
	item, err := m.get(sessionID, id)
	if err != nil {
		return "", err
	}
	return waitSnap(item, yieldMs), nil
}

// Cancel kills a running execution.
func (m *Manager) Cancel(sessionID, id string) (string, error) {
	item, err := m.get(sessionID, id)
	if err != nil {
		return "", err
	}
	item.mu.Lock()
	var cmd *exec.Cmd
	if item.status == "running" {
		item.status = "cancelled"
		cmd = item.cmd
	}
	item.mu.Unlock()
	if cmd != nil {
		killWorker(cmd)
	}
	return waitSnap(item, 500), nil
}

// CloseAll stops every running Code Mode worker and waits briefly for them to be reaped.
func (m *Manager) CloseAll() int {
	m.mu.Lock()
	items := make([]*execution, 0, len(m.items))
	for _, item := range m.items {
		items = append(items, item)
	}
	m.mu.Unlock()

	var dones []chan struct{}
	killed := 0
	for _, item := range items {
		item.mu.Lock()
		var cmd *exec.Cmd
		if item.status == "running" {
			item.status = "cancelled"
			cmd = item.cmd
		}
		item.mu.Unlock()
		if cmd != nil {
			killWorker(cmd)
			killed++
			dones = append(dones, item.done)
		}
	}
	if len(dones) > 0 {
		deadline := time.NewTimer(2 * time.Second)
		defer deadline.Stop()
		for _, ch := range dones {
			select {
			case <-ch:
			case <-deadline.C:
				return killed
			}
		}
	}
	return killed
}

func (m *Manager) get(sessionID, id string) (*execution, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	item := m.items[id]
	if item == nil || item.session != sessionID {
		return nil, toolerr.Newf("unknown execution %s", id)
	}
	return item, nil
}

func (m *Manager) pruneFinishedLocked() {
	var finished []*execution
	for _, item := range m.items {
		select {
		case <-item.done:
		default:
			continue
		}
		item.mu.Lock()
		running := item.status == "running"
		item.mu.Unlock()
		if !running {
			finished = append(finished, item)
		}
	}
	if len(finished) <= maxDoneExecutions {
		return
	}
	sort.Slice(finished, func(i, j int) bool {
		return finished[i].seq < finished[j].seq
	})
	drop := len(finished) - maxDoneExecutions
	for _, item := range finished[:drop] {
		delete(m.items, item.id)
	}
}

func (m *Manager) pump(
	item *execution,
	code string,
	timeout time.Duration,
	toolTimeoutMs int,
	sandboxed bool,
	stdin io.WriteCloser,
	stdout io.Reader,
	stderrBuf *cappedBuffer,
	invoke Invoke,
) {
	var waitOnce sync.Once
	waitCmd := func() {
		waitOnce.Do(func() {
			if item.cmd != nil {
				_ = item.cmd.Wait()
			}
		})
	}
	defer func() {
		_ = stdin.Close()
		item.mu.Lock()
		stillRunning := item.status == "running"
		cmd := item.cmd
		item.mu.Unlock()
		if stillRunning && cmd != nil {
			killWorker(cmd)
		}
		waitCmd()
		item.once.Do(func() { close(item.done) })
	}()

	timer := time.AfterFunc(timeout, func() {
		item.mu.Lock()
		if item.status == "running" {
			item.status = "failed"
			item.errText = fmt.Sprintf("execution timed out after %gs", timeout.Seconds())
			cmd := item.cmd
			item.mu.Unlock()
			killWorker(cmd)
			return
		}
		item.mu.Unlock()
	})
	defer timer.Stop()

	enc := json.NewEncoder(stdin)
	_ = enc.Encode(map[string]any{"type": "run", "code": code, "tool_timeout_ms": toolTimeoutMs})
	sc := bufio.NewScanner(stdout)
	sc.Buffer(make([]byte, 64*1024), 10*1024*1024)
	for sc.Scan() {
		var msg map[string]any
		if json.Unmarshal(sc.Bytes(), &msg) != nil {
			continue
		}
		switch msg["type"] {
		case "log":
			item.mu.Lock()
			if !item.logsTruncated {
				if len(item.logs) >= maxLogs {
					item.logsTruncated = true
				} else {
					line := clipRunes(fmt.Sprint(msg["line"]), maxLogChars)
					if item.logBytes+len(line) > maxLogTotalBytes {
						item.logsTruncated = true
						if len(item.logs) == 0 {
							remain := maxLogTotalBytes - len("…")
							trimmed := trimUTF8Bytes(line, remain) + "…"
							item.logs = append(item.logs, trimmed)
							item.logBytes += len(trimmed)
						}
					} else {
						item.logs = append(item.logs, line)
						item.logBytes += len(line)
					}
				}
			}
			item.mu.Unlock()
		case "call":
			reply := invokeTool(item, fmt.Sprint(msg["name"]), msg["args"], sandboxed, invoke)
			reply["id"] = msg["id"]
			_ = enc.Encode(reply)
			if fatal, _ := reply["fatal"].(bool); fatal {
				item.mu.Lock()
				if item.status == "running" {
					item.status = "failed"
					item.errText = fmt.Sprint(reply["text"])
				}
				cmd := item.cmd
				item.mu.Unlock()
				killWorker(cmd)
				return
			}
		case "done":
			item.mu.Lock()
			item.result = msg["result"]
			if item.status == "running" {
				item.status = "completed"
			}
			item.mu.Unlock()
			return
		case "error":
			item.mu.Lock()
			if item.status == "running" {
				item.status = "failed"
				item.errText = fmt.Sprint(msg["error"])
			}
			item.mu.Unlock()
			return
		}
	}

	waitCmd()
	item.mu.Lock()
	if item.status == "running" {
		item.status = "failed"
		detail := strings.TrimSpace(stderrBuf.String())
		if detail != "" {
			item.errText = detail
		} else {
			item.errText = "execute worker exited unexpectedly"
		}
	}
	item.mu.Unlock()
}

func invokeTool(item *execution, name string, args any, sandboxed bool, invoke Invoke) map[string]any {
	obj, ok := args.(map[string]any)
	if !ok {
		return map[string]any{"text": name + " arguments must be a dict", "isError": true}
	}
	if !sandboxed && name == "run_command" {
		if v, exists := obj["Confirm"]; exists && v != nil && v != false {
			return map[string]any{"text": "Confirm=true is not allowed inside execute; call run_command directly after user confirmation.", "isError": true}
		}
	}
	item.mu.Lock()
	item.calls++
	calls := item.calls
	session := item.session
	item.mu.Unlock()
	if calls > maxCalls {
		return map[string]any{"text": fmt.Sprintf("script exceeded %d tool calls", maxCalls), "isError": true, "fatal": true}
	}
	text, err := invoke(session, name, obj)
	if err != nil {
		return map[string]any{"text": err.Error(), "isError": true}
	}
	return map[string]any{"text": text, "isError": false}
}

func waitSnap(item *execution, yieldMs int) string {
	if yieldMs < 1 {
		yieldMs = 1
	}
	timer := time.NewTimer(time.Duration(yieldMs) * time.Millisecond)
	defer timer.Stop()
	select {
	case <-item.done:
	case <-timer.C:
	}
	item.mu.Lock()
	status := item.status
	var result any
	if status == "completed" {
		result = item.result
	}
	errText := item.errText
	logs := append([]string(nil), item.logs...)
	logsTruncated := item.logsTruncated
	item.mu.Unlock()
	return snapshot(item.id, status, status == "running", result, errText, logs, logsTruncated)
}

func snapshot(id, status string, running bool, result any, errText string, logs []string, logsTruncated bool) string {
	if logs == nil {
		logs = []string{}
	}
	payload := map[string]any{"execution_id": id, "status": status, "running": running, "logs": logs}
	if logsTruncated {
		payload["logs_truncated"] = true
	}
	if status == "completed" {
		bounded, truncated := truncateResult(result, maxResultBytes)
		payload["result"] = bounded
		if truncated {
			payload["truncated"] = true
			payload["truncation_note"] = "Result exceeded 24 KB and was truncated. Filter or summarize inside execute, or write to a workspace file and read with read_file."
		}
	}
	if errText != "" {
		if len(errText) > maxErrorBytes {
			errText = trimUTF8Bytes(errText, maxErrorBytes-len("…")) + "…"
		}
		payload["error"] = errText
	}
	raw, _ := json.Marshal(payload)
	return string(raw)
}

func truncateResult(result any, maxBytes int) (any, bool) {
	raw, err := json.Marshal(result)
	if err == nil && len(raw) <= maxBytes {
		return result, false
	}
	var text string
	switch v := result.(type) {
	case string:
		text = v
	default:
		if err == nil {
			text = string(raw)
		} else {
			text = fmt.Sprint(result)
		}
	}
	budget := maxBytes - 4
	if budget < 0 {
		budget = 0
	}
	for {
		preview := trimUTF8Bytes(text, budget) + "…"
		enc, mErr := json.Marshal(preview)
		if (mErr == nil && len(enc) <= maxBytes) || budget == 0 {
			return preview, true
		}
		next := budget * maxBytes / len(enc)
		if next >= budget {
			next = budget - 16
		}
		if next < 0 {
			next = 0
		}
		budget = next
	}
}

func trimUTF8Bytes(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	if maxBytes <= 0 {
		return ""
	}
	end := maxBytes
	for end > 0 && !utf8.RuneStart(s[end]) {
		end--
	}
	return s[:end]
}

func workerEnv() []string {
	env := []string{"PATH=" + os.Getenv("PATH")}
	for _, key := range []string{"SYSTEMROOT", "COMSPEC", "TEMP", "TMP"} {
		if val := os.Getenv(key); val != "" {
			env = append(env, key+"="+val)
		}
	}
	return env
}

func clipRunes(text string, limit int) string {
	if limit <= 0 {
		return ""
	}
	if utf8.RuneCountInString(text) <= limit {
		return text
	}
	runes := []rune(text)
	if len(runes) <= limit {
		return text
	}
	return string(runes[:limit]) + "…"
}

type cappedBuffer struct {
	mu    sync.Mutex
	limit int
	buf   bytes.Buffer
}

func newCappedBuffer(limit int) *cappedBuffer {
	return &cappedBuffer{limit: limit}
}

func (b *cappedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if remain := b.limit - b.buf.Len(); remain > 0 {
		if len(p) <= remain {
			_, _ = b.buf.Write(p)
		} else {
			_, _ = b.buf.Write(p[:remain])
		}
	}
	return len(p), nil
}

func (b *cappedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func closed() chan struct{} {
	ch := make(chan struct{})
	close(ch)
	return ch
}

func newID() string {
	var buf [16]byte
	if _, err := rand.Read(buf[:]); err == nil {
		return hex.EncodeToString(buf[:])
	}
	return strconvHex(time.Now().UnixNano())
}

func strconvHex(n int64) string {
	const digits = "0123456789abcdef"
	buf := make([]byte, 16)
	for i := 15; i >= 0; i-- {
		buf[i] = digits[n&0xf]
		n >>= 4
	}
	return string(buf)
}
