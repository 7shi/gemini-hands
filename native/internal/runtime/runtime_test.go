package runtime

import (
	"encoding/json"
	"os"
	"path/filepath"
	stdruntime "runtime"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestCanonicalFollowsSymlinkBeforeDotDot(t *testing.T) {
	root := t.TempDir()
	outside := t.TempDir()
	if err := os.Mkdir(filepath.Join(outside, "dir"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(outside, "secret"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outside, "dir"), filepath.Join(root, "link")); err != nil {
		t.Fatal(err)
	}
	got := Canonical(root + "/link/../secret")
	want := Canonical(filepath.Join(outside, "secret"))
	if got != want {
		t.Fatalf("canonical %s, want %s", got, want)
	}
	rt := New(1000, root)
	if _, err := rt.EnsureAllowed(root + "/link/../secret"); err == nil {
		t.Fatal("symlink escape should be denied")
	}
	inside := filepath.Join(root, "note.txt")
	if _, err := rt.EnsureAllowed(inside); err != nil {
		t.Fatal(err)
	}
}

func TestSensitivePathInsideWorkspaceIsDenied(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	rt := New(1000, home)
	if _, err := rt.EnsureAllowed(filepath.Join(home, ".ssh", "id_rsa")); err == nil {
		t.Fatal("ssh key should be denied")
	}
}

func TestClaimBlocksTheOtherSession(t *testing.T) {
	root := t.TempDir()
	rt := New(1000, root)
	path := filepath.Join(root, "shared.txt")
	alpha := rt.Session("alpha")
	if err := rt.EnsureClaim(alpha, path); err != nil {
		t.Fatal(err)
	}
	beta := rt.Session("beta")
	if err := rt.EnsureClaim(beta, path); err == nil {
		t.Fatal("second session should be blocked")
	}
	if err := rt.EnsureClaim(alpha, path); err != nil {
		t.Fatal(err)
	}
}

func TestCommandStartsInTheWorkspace(t *testing.T) {
	root := t.TempDir()
	rt := New(2000, root)
	session := rt.Session("alpha")
	text, err := RunCommand(rt, session, "pwd", false, 5000, false)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text, root) || !strings.Contains(text, "code 0") {
		t.Fatalf("pwd: %s", text)
	}
}

func TestCommandReturnsOutput(t *testing.T) {
	rt := New(2000, t.TempDir())
	text, err := RunCommand(rt, rt.Session("alpha"), "printf ready", false, 5000, false)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text, "ready") || !strings.Contains(text, "code 0") {
		t.Fatalf("printf: %s", text)
	}
}

func TestDestructiveCommandRequiresConfirmation(t *testing.T) {
	rt := New(2000, t.TempDir())
	rt.SetSandbox(false)
	if _, err := RunCommand(rt, rt.Session("alpha"), "rm -rf /", false, 5000, false); err == nil {
		t.Fatal("expected refusal")
	}
	text, err := RunCommand(rt, rt.Session("alpha"), "git reset --hard", false, 5000, true)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(text, "Refused") {
		t.Fatalf("confirmed command was refused: %s", text)
	}
}

func TestLongCommandReturnsATask(t *testing.T) {
	rt := New(3000, t.TempDir())
	session := rt.Session("alpha")
	started, err := RunCommand(rt, session, "sleep 0.8; printf done", false, 500, false)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(started, "task id:") {
		t.Fatalf("expected a task: %s", started)
	}
	taskID := strings.TrimSpace(strings.Split(strings.Split(started, "task id: ")[1], "\n")[0])
	finished, err := ManageTask(rt, session, "status", taskID, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(finished, "done") || !strings.Contains(finished, "code 0") {
		t.Fatalf("status: %s", finished)
	}
	t.Cleanup(func() { rt.KillAll() })
}

func TestKilledBackgroundTaskReportsCanceled(t *testing.T) {
	rt := New(2000, t.TempDir())
	session := rt.Session("alpha")
	started, err := RunCommand(rt, session, "sleep 30", false, 500, false)
	if err != nil {
		t.Fatal(err)
	}
	taskID := strings.TrimSpace(strings.Split(strings.Split(started, "task id: ")[1], "\n")[0])
	if _, err := ManageTask(rt, session, "kill", taskID, nil); err != nil {
		t.Fatal(err)
	}
	status, err := ManageTask(rt, session, "status", taskID, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(status, "canceled") {
		t.Fatalf("status: %s", status)
	}
}

func TestAuditLogJSONLAndUTF8Clip(t *testing.T) {
	longCN := strings.Repeat("中", 600)
	clipped := clip(longCN, 500)
	if !utf8.ValidString(clipped) || utf8.RuneCountInString(clipped) != 501 {
		t.Fatalf("clipped runes=%d valid=%v", utf8.RuneCountInString(clipped), utf8.ValidString(clipped))
	}
	dir := t.TempDir()
	logPath := filepath.Join(dir, "sub", "audit.jsonl")
	rt := New(1000, dir)
	rt.SetAuditLog(logPath)
	rt.Record("sess-1", "read_file", `{"Path":"/a/中文"}`, "内容", false)

	data, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(lines) != 1 {
		t.Fatalf("expected 1 line, got %d: %s", len(lines), string(data))
	}
	var rec map[string]any
	if err := json.Unmarshal([]byte(lines[0]), &rec); err != nil {
		t.Fatal(err)
	}
	if rec["tool"] != "read_file" || rec["session"] != "sess-1" || rec["isError"] != false {
		t.Fatalf("record %#v", rec)
	}
	if stdruntime.GOOS != "windows" {
		info, err := os.Stat(logPath)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0o600 {
			t.Fatalf("mode %v", info.Mode().Perm())
		}
	}

	// Rotation when existing file meets maxAuditFileBytes.
	if err := os.WriteFile(logPath, make([]byte, maxAuditFileBytes), 0o600); err != nil {
		t.Fatal(err)
	}
	rt.Record("sess-1", "write_file", `{}`, "ok", false)
	if _, err := os.Stat(logPath + ".1"); err != nil {
		t.Fatalf("expected rotated backup: %v", err)
	}
	after, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(after), `"tool":"write_file"`) {
		t.Fatalf("rotated file missing new entry: %s", string(after))
	}
}

func TestKillAllInvokesOnClose(t *testing.T) {
	rt := New(1000, t.TempDir())
	called := 0
	rt.OnClose(func() { called++ })
	rt.OnClose(nil)
	rt.KillAll()
	if called != 1 {
		t.Fatalf("OnClose called %d times, want 1", called)
	}
}

func TestMaxDoneTasksPruning(t *testing.T) {
	rt := New(1000, t.TempDir())
	session := rt.Session("alpha")
	total := maxDoneTasks + 5
	for i := 1; i <= total; i++ {
		ch := make(chan struct{})
		close(ch)
		task := &Task{
			ID:      session.ID + "/task-" + string(rune('a'+i-1)),
			Command: "echo",
			seq:     i,
			Status:  "DONE",
			done:    ch,
		}
		rt.remember(session, task)
	}
	if len(session.tasks) != maxDoneTasks {
		t.Fatalf("kept %d tasks, want %d", len(session.tasks), maxDoneTasks)
	}
	for i := 1; i <= 5; i++ {
		oldID := session.ID + "/task-" + string(rune('a'+i-1))
		if _, exists := session.tasks[oldID]; exists {
			t.Fatalf("oldest finished task %s should have been pruned", oldID)
		}
	}
	newestID := session.ID + "/task-" + string(rune('a'+total-1))
	if _, exists := session.tasks[newestID]; !exists {
		t.Fatalf("newest finished task %s should remain", newestID)
	}
}

func TestManageTaskListClipsLongCommand(t *testing.T) {
	rt := New(500, t.TempDir())
	t.Cleanup(func() { rt.KillAll() })
	session := rt.Session("alpha")
	longCmd := "sleep 5\n# " + strings.Repeat("a", 400)
	started, err := RunCommand(rt, session, longCmd, false, 200, false)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(started, "task id:") {
		t.Fatalf("expected background task: %s", started)
	}
	listed, err := ManageTask(rt, session, "list", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(listed, "\n") {
		t.Fatalf("expected single line list output, got %q", listed)
	}
	if !strings.Contains(listed, "…") || len(listed) > 260 {
		t.Fatalf("expected clipped command in task list, got len=%d %q", len(listed), listed)
	}
}
