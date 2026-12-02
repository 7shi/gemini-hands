package runtime

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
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
	want := filepath.Join(outside, "secret")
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
