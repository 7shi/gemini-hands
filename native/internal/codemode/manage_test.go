package codemode

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/luckfu/gemini-hands/native/internal/runtime"
)

func TestMain(m *testing.M) {
	if IsWorker(os.Args[1:]) {
		RunWorker()
		return
	}
	os.Exit(m.Run())
}

func decodeSnap(t *testing.T, raw string) map[string]any {
	t.Helper()
	var out map[string]any
	if err := json.Unmarshal([]byte(raw), &out); err != nil {
		t.Fatalf("unmarshal %q: %v", raw, err)
	}
	return out
}

func TestManagerCapturesPrintLogsAndClips(t *testing.T) {
	mgr := NewManager()
	t.Cleanup(func() { mgr.CloseAll() })
	rt := runtime.New(2000, t.TempDir())
	code := "print('hello', 1)\nprint('你好世界', 2)\nprint('" + strings.Repeat("中", 2500) + "')\nreturn 'ok'\n"
	raw, err := mgr.Start(rt, "s1", code, 5000, func(string, string, map[string]any) (string, error) {
		return "", nil
	})
	if err != nil {
		t.Fatal(err)
	}
	snap := decodeSnap(t, raw)
	if snap["status"] != "completed" || snap["result"] != "ok" {
		t.Fatalf("snap %#v", snap)
	}
	logs, _ := snap["logs"].([]any)
	if len(logs) != 3 {
		t.Fatalf("logs %#v", logs)
	}
	if logs[0] != "hello 1" || logs[1] != "你好世界 2" {
		t.Fatalf("unexpected logs %#v", logs[:2])
	}
	longLog, _ := logs[2].(string)
	if !utf8.ValidString(longLog) || utf8.RuneCountInString(longLog) != maxLogChars+1 {
		t.Fatalf("long log runes=%d valid=%v", utf8.RuneCountInString(longLog), utf8.ValidString(longLog))
	}
}

func TestManagerTimeoutKillsInfiniteLoop(t *testing.T) {
	mgr := NewManager()
	mgr.timeout = 300 * time.Millisecond
	t.Cleanup(func() { mgr.CloseAll() })
	rt := runtime.New(2000, t.TempDir())
	raw, err := mgr.Start(rt, "s1", "while True:\n    pass\n", 3000, func(string, string, map[string]any) (string, error) {
		return "", nil
	})
	if err != nil {
		t.Fatal(err)
	}
	snap := decodeSnap(t, raw)
	if snap["status"] != "failed" || snap["running"] != false {
		t.Fatalf("snap %#v", snap)
	}
	errMsg, _ := snap["error"].(string)
	if !strings.Contains(errMsg, "timed out") {
		t.Fatalf("expected timeout error, got %q", errMsg)
	}
}

func TestManagerCancelAndCloseAll(t *testing.T) {
	mgr := NewManager()
	t.Cleanup(func() { mgr.CloseAll() })
	rt := runtime.New(2000, t.TempDir())
	noop := func(string, string, map[string]any) (string, error) { return "", nil }

	raw1, err := mgr.Start(rt, "s1", "await sleep(30)\nreturn 1\n", 50, noop)
	if err != nil {
		t.Fatal(err)
	}
	snap1 := decodeSnap(t, raw1)
	if snap1["running"] != true {
		t.Fatalf("expected running, got %#v", snap1)
	}
	id1 := snap1["execution_id"].(string)
	canceledRaw, err := mgr.Cancel("s1", id1)
	if err != nil {
		t.Fatal(err)
	}
	canceled := decodeSnap(t, canceledRaw)
	if canceled["status"] != "cancelled" || canceled["running"] != false {
		t.Fatalf("cancel snap %#v", canceled)
	}

	raw2, err := mgr.Start(rt, "s1", "await sleep(30)\nreturn 2\n", 50, noop)
	if err != nil {
		t.Fatal(err)
	}
	snap2 := decodeSnap(t, raw2)
	if snap2["running"] != true {
		t.Fatalf("expected second script running, got %#v", snap2)
	}
	id2 := snap2["execution_id"].(string)
	if killed := mgr.CloseAll(); killed != 1 {
		t.Fatalf("CloseAll killed %d, want 1", killed)
	}
	polledRaw, err := mgr.Poll("s1", id2, 500)
	if err != nil {
		t.Fatal(err)
	}
	polled := decodeSnap(t, polledRaw)
	if polled["status"] != "cancelled" || polled["running"] != false {
		t.Fatalf("polled after CloseAll %#v", polled)
	}
}

func TestManagerTruncatesLargeResultAndLogs(t *testing.T) {
	mgr := NewManager()
	t.Cleanup(func() { mgr.CloseAll() })
	rt := runtime.New(2000, t.TempDir())
	noop := func(string, string, map[string]any) (string, error) { return "", nil }

	// 1. Oversized UTF-8 string result (~36 KB > 24 KB limit).
	bigStrCode := "return '" + strings.Repeat("中", 12000) + "'\n"
	rawStr, err := mgr.Start(rt, "s1", bigStrCode, 5000, noop)
	if err != nil {
		t.Fatal(err)
	}
	if len(rawStr) > maxResultBytes+4*1024 {
		t.Fatalf("oversized snapshot len=%d", len(rawStr))
	}
	snapStr := decodeSnap(t, rawStr)
	if snapStr["status"] != "completed" || snapStr["truncated"] != true {
		t.Fatalf("expected truncated=true, got %#v", snapStr)
	}
	note, _ := snapStr["truncation_note"].(string)
	if note == "" {
		t.Fatalf("missing truncation_note: %#v", snapStr)
	}
	preview, ok := snapStr["result"].(string)
	if !ok || !utf8.ValidString(preview) || len(preview) > maxResultBytes {
		t.Fatalf("invalid truncated result: ok=%v valid=%v len=%d", ok, utf8.ValidString(preview), len(preview))
	}

	// 2. Oversized non-string result (list > 30 KB JSON).
	bigListCode := "return ['" + strings.Repeat("x", 500) + "' for i in range(80)]\n"
	rawList, err := mgr.Start(rt, "s1", bigListCode, 5000, noop)
	if err != nil {
		t.Fatal(err)
	}
	snapList := decodeSnap(t, rawList)
	if snapList["status"] != "completed" || snapList["truncated"] != true {
		t.Fatalf("expected truncated list snapshot, got %#v", snapList)
	}

	// 3. Oversized logs (~25 KB printed > 8 KB log byte budget).
	bigLogsCode := "for i in range(50):\n    print('" + strings.Repeat("L", 500) + "')\nreturn 'done'\n"
	rawLogs, err := mgr.Start(rt, "s1", bigLogsCode, 5000, noop)
	if err != nil {
		t.Fatal(err)
	}
	snapLogs := decodeSnap(t, rawLogs)
	if snapLogs["status"] != "completed" || snapLogs["logs_truncated"] != true {
		t.Fatalf("expected logs_truncated=true, got %#v", snapLogs)
	}
	logs, _ := snapLogs["logs"].([]any)
	totalLogBytes := 0
	for _, entry := range logs {
		totalLogBytes += len(entry.(string))
	}
	if totalLogBytes > maxLogTotalBytes {
		t.Fatalf("log bytes=%d exceeded budget %d", totalLogBytes, maxLogTotalBytes)
	}
}
