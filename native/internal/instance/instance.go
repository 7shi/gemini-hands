package instance

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/luckfu/gemini-hands/native/internal/config"
	"github.com/luckfu/gemini-hands/native/internal/i18n"
)

// Live is a Gemini Hands HTTP process.
type Live struct {
	PID        int
	ListenHost string
	ListenPort int
	MCPURLs    []string
}

// AlreadyRunning means a second serve should not bind.
type AlreadyRunning struct{ Live Live }

func (e *AlreadyRunning) Error() string { return Format(e.Live) }

func path() string { return filepath.Join(config.Dir(), "http.json") }

// Find returns the recorded server when it is still alive.
func Find(cfg *config.Config) *Live {
	me := os.Getpid()
	recorded := read()
	if recorded != nil && recorded.PID != me && serving(*recorded) {
		return recorded
	}
	if recorded != nil && !serving(*recorded) {
		Clear(true)
	}
	if cfg == nil {
		return nil
	}
	pid := ListenerPID(cfg.ListenPort)
	if pid == 0 || pid == me || !IsOurs(pid) {
		return nil
	}
	endpoint := config.ResolveEndpoint(*cfg)
	return &Live{PID: pid, ListenHost: endpoint.ListenHost, ListenPort: cfg.ListenPort, MCPURLs: endpoint.MCPURLs}
}

// Record writes http.json for this process.
func Record(cfg config.Config) error {
	endpoint := config.ResolveEndpoint(cfg)
	if err := os.MkdirAll(config.Dir(), 0o700); err != nil {
		return err
	}
	body, _ := json.MarshalIndent(map[string]any{
		"pid": os.Getpid(), "listenHost": endpoint.ListenHost,
		"listenPort": endpoint.ListenPort, "mcpUrls": endpoint.MCPURLs,
	}, "", "  ")
	body = append(body, '\n')
	target := path()
	if err := os.WriteFile(target+".tmp", body, 0o600); err != nil {
		return err
	}
	return os.Rename(target+".tmp", target)
}

// Clear removes http.json when it belongs to this process, or always when force is set.
func Clear(force bool) {
	data, err := os.ReadFile(path())
	if err != nil {
		return
	}
	var raw map[string]any
	if json.Unmarshal(data, &raw) != nil {
		return
	}
	pid, _ := raw["pid"].(float64)
	if !force && int(pid) != os.Getpid() {
		return
	}
	_ = os.Remove(path())
}

// Stop sends SIGTERM, then SIGKILL, to the running server.
func Stop(cfg *config.Config) *Live {
	live := Find(cfg)
	if live == nil {
		return nil
	}
	_ = signalPID(live.PID, sigTerm)
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if !Alive(live.PID) {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if Alive(live.PID) {
		_ = signalPID(live.PID, sigKill)
	}
	Clear(true)
	return live
}

// Format is the "already running" message.
func Format(live Live) string {
	var urls strings.Builder
	for _, url := range live.MCPURLs {
		urls.WriteString("  ")
		urls.WriteString(url)
		urls.WriteByte('\n')
	}
	return i18n.T("live.running", map[string]any{
		"pid": live.PID, "host": live.ListenHost, "port": live.ListenPort, "urls": strings.TrimRight(urls.String(), "\n"),
	})
}

// IsOurs reports whether pid looks like this server and not a stdio worker or cloudflared.
func IsOurs(pid int) bool {
	command := strings.ToLower(Command(pid))
	if command == "" || strings.Contains(command, "cloudflared") {
		return false
	}
	names := []string{"gemini-hands", "gemini_hands", "gemini-space", "gemini_space"}
	found := false
	for _, name := range names {
		if strings.Contains(command, name) {
			found = true
			break
		}
	}
	if !found {
		return false
	}
	for _, field := range strings.Fields(command) {
		if field == "stdio" || strings.HasSuffix(field, "/stdio") {
			return false
		}
	}
	return true
}

// Alive reports whether pid exists.
func Alive(pid int) bool {
	if pid <= 0 {
		return false
	}
	return signalPID(pid, 0) == nil
}

// Command is the process command line.
func Command(pid int) string {
	out, err := exec.Command("ps", "-p", strconv.Itoa(pid), "-o", "command=").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// ListenerPID is the process listening on port, or 0.
func ListenerPID(port int) int {
	out, err := exec.Command("lsof", "-nP", "-t", "-iTCP:"+strconv.Itoa(port), "-sTCP:LISTEN").Output()
	if err != nil {
		return 0
	}
	for _, line := range strings.Split(string(out), "\n") {
		line = strings.TrimSpace(line)
		if n, err := strconv.Atoi(line); err == nil {
			return n
		}
	}
	return 0
}

func serving(live Live) bool {
	return Alive(live.PID) && IsOurs(live.PID)
}

func read() *Live {
	data, err := os.ReadFile(path())
	if err != nil {
		return nil
	}
	var raw map[string]any
	if json.Unmarshal(data, &raw) != nil {
		return nil
	}
	pid, ok1 := raw["pid"].(float64)
	port, ok2 := raw["listenPort"].(float64)
	host, ok3 := raw["listenHost"].(string)
	if !ok1 || !ok2 || !ok3 {
		return nil
	}
	var urls []string
	if list, ok := raw["mcpUrls"].([]any); ok {
		for _, item := range list {
			if s, ok := item.(string); ok {
				urls = append(urls, s)
			}
		}
	}
	return &Live{PID: int(pid), ListenHost: host, ListenPort: int(port), MCPURLs: urls}
}
