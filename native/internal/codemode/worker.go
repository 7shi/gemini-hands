package codemode

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"sync"
	"time"
)

var sendMu sync.Mutex

// RunWorker is the isolated subprocess. It has no access to the server's memory.
func RunWorker() {
	in := bufio.NewReader(os.Stdin)
	line, err := in.ReadBytes('\n')
	if err != nil {
		return
	}
	var init map[string]any
	if json.Unmarshal(line, &init) != nil {
		send(map[string]any{"type": "error", "error": "worker did not receive a run request"})
		return
	}
	code, _ := init["code"].(string)
	toolTimeout := 65 * time.Second
	if raw, ok := init["tool_timeout_ms"].(float64); ok && raw > 0 {
		toolTimeout = time.Duration(raw) * time.Millisecond
	}
	replies := make(chan map[string]any, 8)
	go func() {
		for {
			raw, err := in.ReadBytes('\n')
			if err != nil {
				close(replies)
				return
			}
			var msg map[string]any
			if json.Unmarshal(raw, &msg) == nil {
				replies <- msg
			}
		}
	}()
	var mu sync.Mutex
	var next int64
	result, err := ExecLogged(code, func(name string, args map[string]any) (map[string]any, error) {
		mu.Lock()
		next++
		id := next
		send(map[string]any{"type": "call", "id": id, "name": name, "args": args})
		mu.Unlock()
		timer := time.NewTimer(toolTimeout)
		defer timer.Stop()
		select {
		case msg, ok := <-replies:
			if !ok {
				return nil, fmt.Errorf("parent connection closed")
			}
			if fatal, _ := msg["fatal"].(bool); fatal {
				return nil, fmt.Errorf("%v", msg["text"])
			}
			text, _ := msg["text"].(string)
			isErr, _ := msg["isError"].(bool)
			return map[string]any{"text": text, "isError": isErr}, nil
		case <-timer.C:
			return nil, fmt.Errorf("tool call timed out")
		}
	}, func(line string) {
		send(map[string]any{"type": "log", "line": line})
	})
	if err != nil {
		send(map[string]any{"type": "error", "error": err.Error()})
		return
	}
	send(map[string]any{"type": "done", "result": result})
}

func send(payload map[string]any) {
	raw, err := json.Marshal(payload)
	if err != nil {
		return
	}
	sendMu.Lock()
	defer sendMu.Unlock()
	_, _ = os.Stdout.Write(append(raw, '\n'))
}
