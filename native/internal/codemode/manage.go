package codemode

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"

	"github.com/luckfu/gemini-hands/native/internal/runtime"
	"github.com/luckfu/gemini-hands/native/internal/toolerr"
)

// Invoke runs a tool for the worker. It is injected so this package does not import tools.
type Invoke func(sessionID, name string, args map[string]any) (string, error)

const (
	maxCalls   = 64
	maxRunning = 6
	maxSeconds = 120
	workerFlag = "--gemini-hands-code-worker"
)

// WorkerFlag is the argv switch for the isolated worker process.
func WorkerFlag() string { return workerFlag }

// IsWorker reports whether this process is the isolated worker.
func IsWorker(args []string) bool { return len(args) > 0 && args[0] == workerFlag }

// Manager tracks execute snippets for one server.
type Manager struct {
	mu    sync.Mutex
	items map[string]*execution
}

// NewManager returns an empty execution table.
func NewManager() *Manager { return &Manager{items: map[string]*execution{}} }

type execution struct {
	id, session string
	status      string
	result      any
	errText     string
	logs        []string
	calls       int
	done        chan struct{}
	cmd         *exec.Cmd
	once        sync.Once
}

// Start validates code, launches the worker, and waits up to yieldMs.
func (m *Manager) Start(rt *runtime.Runtime, sessionID, code string, yieldMs int, invoke Invoke) (string, error) {
	if strings.TrimSpace(code) == "" {
		return "", toolerr.New("execute requires code")
	}
	m.mu.Lock()
	running := 0
	for _, item := range m.items {
		if item.status == "running" {
			running++
		}
	}
	m.mu.Unlock()
	if running >= maxRunning {
		return "", toolerr.Newf("Already running %d scripts. Poll or cancel one first.", maxRunning)
	}
	id := newID()
	if err := Validate(code); err != nil {
		m.mu.Lock()
		m.items[id] = &execution{id: id, session: sessionID, status: "failed", errText: err.Error(), done: closed()}
		m.mu.Unlock()
		return snapshot(id, "failed", false, nil, err.Error(), nil), nil
	}
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	cmd := exec.Command(exe, workerFlag)
	cmd.Env = []string{"PATH=" + os.Getenv("PATH")}
	setWorkerAttr(cmd)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return "", err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return "", err
	}
	if err := cmd.Start(); err != nil {
		return "", err
	}
	item := &execution{id: id, session: sessionID, status: "running", done: make(chan struct{}), cmd: cmd}
	m.mu.Lock()
	m.items[id] = item
	m.mu.Unlock()
	go m.pump(rt, item, code, stdin, stdout, invoke)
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
	if item.status == "running" {
		killWorker(item.cmd)
		item.status = "cancelled"
		item.once.Do(func() { close(item.done) })
	}
	return waitSnap(item, 50), nil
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

func (m *Manager) pump(rt *runtime.Runtime, item *execution, code string, stdin io.WriteCloser, stdout io.Reader, invoke Invoke) {
	defer item.once.Do(func() { close(item.done) })
	defer stdin.Close()
	enc := json.NewEncoder(stdin)
	_ = enc.Encode(map[string]any{"type": "run", "code": code})
	sc := bufio.NewScanner(stdout)
	sc.Buffer(make([]byte, 64*1024), 10*1024*1024)
	deadline := time.Now().Add(maxSeconds * time.Second)
	for time.Now().Before(deadline) {
		if !sc.Scan() {
			if item.status == "running" {
				item.status = "failed"
				item.errText = "execute worker exited unexpectedly"
			}
			return
		}
		var msg map[string]any
		if json.Unmarshal(sc.Bytes(), &msg) != nil {
			continue
		}
		switch msg["type"] {
		case "call":
			item.calls++
			reply := invokeTool(item, fmt.Sprint(msg["name"]), msg["args"], invoke)
			reply["id"] = msg["id"]
			_ = enc.Encode(reply)
			if fatal, _ := reply["fatal"].(bool); fatal {
				item.status = "failed"
				item.errText = fmt.Sprint(reply["text"])
				killWorker(item.cmd)
				return
			}
		case "done":
			item.result = msg["result"]
			if item.status == "running" {
				item.status = "completed"
			}
			return
		case "error":
			if item.status == "running" {
				item.status = "failed"
				item.errText = fmt.Sprint(msg["error"])
			}
			return
		}
	}
	killWorker(item.cmd)
	if item.status == "running" {
		item.status = "failed"
		item.errText = fmt.Sprintf("execution timed out after %gs", float64(maxSeconds))
	}
}

func invokeTool(item *execution, name string, args any, invoke Invoke) map[string]any {
	obj, ok := args.(map[string]any)
	if !ok {
		return map[string]any{"text": name + " arguments must be a dict", "isError": true}
	}
	if name == "run_command" {
		if v, exists := obj["Confirm"]; exists && v != nil && v != false {
			return map[string]any{"text": "Confirm=true is not allowed inside execute; call run_command directly after user confirmation.", "isError": true}
		}
	}
	if item.calls > maxCalls {
		return map[string]any{"text": fmt.Sprintf("script exceeded %d tool calls", maxCalls), "isError": true, "fatal": true}
	}
	text, err := invoke(item.session, name, obj)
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
	var result any
	if item.status == "completed" {
		result = item.result
	}
	return snapshot(item.id, item.status, item.status == "running", result, item.errText, item.logs)
}

func snapshot(id, status string, running bool, result any, errText string, logs []string) string {
	if logs == nil {
		logs = []string{}
	}
	payload := map[string]any{"execution_id": id, "status": status, "running": running, "logs": logs}
	if status == "completed" {
		payload["result"] = result
	}
	if errText != "" {
		payload["error"] = errText
	}
	raw, _ := json.Marshal(payload)
	return string(raw)
}

func closed() chan struct{} {
	ch := make(chan struct{})
	close(ch)
	return ch
}

func newID() string {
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
