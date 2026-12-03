//go:build darwin

package runtime

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestSeatbeltConfinesWritesAndSensitivePaths(t *testing.T) {
	if _, err := os.Stat(sandboxExecPath); err != nil {
		t.Skip("sandbox-exec unavailable")
	}

	ws := Canonical(t.TempDir())
	outsideDir := Canonical(t.TempDir())
	sbTmp := Canonical(t.TempDir())
	secretDir := Canonical(t.TempDir())

	t.Setenv("TMPDIR", sbTmp)
	t.Setenv("GEMINI_HANDS_HOME", secretDir)

	secretFile := filepath.Join(secretDir, "token.txt")
	if err := os.WriteFile(secretFile, []byte("SECRET_123\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	auditPath := filepath.Join(ws, "audit.jsonl")
	rt := New(5000, ws)
	t.Cleanup(func() { rt.KillAll() })
	if !rt.SandboxActive() || rt.SandboxMode() != "seatbelt" {
		t.Fatalf("expected active seatbelt sandbox, active=%v mode=%q", rt.SandboxActive(), rt.SandboxMode())
	}
	rt.SetAuditLog(auditPath)
	rt.Record("s1", "init", "{}", "ok", false)

	session := rt.Session("alpha")

	// 1. Inside workspace: read/write/delete/rm -rf subdir/git reset --hard succeed without Confirm.
	insideCmd := strings.Join([]string{
		"mkdir -p sub",
		"echo hi > sub/a.txt",
		"rm -rf sub",
		"git init -q",
		"git config user.email a@b.example",
		"git config user.name Tester",
		"echo v1 > f.txt",
		"git add f.txt",
		"git commit -qm init",
		"echo v2 > f.txt",
		"git reset --hard",
	}, " && ")
	out, err := RunCommand(rt, session, insideCmd, false, 5000, false)
	if err != nil {
		t.Fatalf("inside workspace command error: %v", err)
	}
	if !strings.Contains(out, "code 0") {
		t.Fatalf("expected exit 0 inside workspace, got:\n%s", out)
	}
	body, err := os.ReadFile(filepath.Join(ws, "f.txt"))
	if err != nil || string(body) != "v1\n" {
		t.Fatalf("unexpected file state after git reset: %q err=%v", string(body), err)
	}

	// 2. Workspace root itself cannot be unlinked.
	rmRootOut, err := RunCommand(rt, session, "rm -rf "+shellQuoteForTest(ws), false, 5000, false)
	if err != nil {
		t.Fatalf("RunCommand error: %v", err)
	}
	if strings.Contains(rmRootOut, "code 0") || !strings.Contains(rmRootOut, "Operation not permitted") {
		t.Fatalf("expected Operation not permitted when removing workspace root, got:\n%s", rmRootOut)
	}
	if _, statErr := os.Stat(ws); statErr != nil {
		t.Fatalf("workspace root should still exist: %v", statErr)
	}

	// 3. Writes outside workspace (to sibling directory not equal to TMPDIR) are denied by kernel.
	outsideTarget := filepath.Join(outsideDir, "escape.txt")
	touchOut, err := RunCommand(rt, session, "touch "+shellQuoteForTest(outsideTarget), false, 5000, false)
	if err != nil {
		t.Fatalf("RunCommand error: %v", err)
	}
	if strings.Contains(touchOut, "code 0") || !strings.Contains(touchOut, "Operation not permitted") {
		t.Fatalf("expected Operation not permitted for outside touch, got:\n%s", touchOut)
	}
	if _, statErr := os.Stat(outsideTarget); !os.IsNotExist(statErr) {
		t.Fatalf("outside file should not exist: %v", statErr)
	}

	if _, pyErr := exec.LookPath("python3"); pyErr == nil {
		pyCmd := "python3 -c " + shellQuoteForTest("open("+shellQuoteForTest(outsideTarget)+", 'w').write('x')")
		pyOut, err := RunCommand(rt, session, pyCmd, false, 5000, false)
		if err != nil {
			t.Fatalf("RunCommand python3 error: %v", err)
		}
		if strings.Contains(pyOut, "code 0") || !strings.Contains(pyOut, "Operation not permitted") {
			t.Fatalf("expected python3 write escape blocked, got:\n%s", pyOut)
		}
	}

	// 4. Sensitive GEMINI_HANDS_HOME directory cannot be read or modified even by shell commands.
	readSecretOut, err := RunCommand(rt, session, "cat "+shellQuoteForTest(secretFile), false, 5000, false)
	if err != nil {
		t.Fatalf("RunCommand read secret error: %v", err)
	}
	if strings.Contains(readSecretOut, "SECRET_123") || !strings.Contains(readSecretOut, "Operation not permitted") {
		t.Fatalf("expected sensitive read denied, got:\n%s", readSecretOut)
	}

	writeSecretOut, err := RunCommand(rt, session, "touch "+shellQuoteForTest(filepath.Join(secretDir, "evil")), false, 5000, false)
	if err != nil {
		t.Fatalf("RunCommand write secret error: %v", err)
	}
	if strings.Contains(writeSecretOut, "code 0") || !strings.Contains(writeSecretOut, "Operation not permitted") {
		t.Fatalf("expected sensitive write denied, got:\n%s", writeSecretOut)
	}

	// 5. Custom audit log inside workspace is protected from command tampering.
	auditOut, err := RunCommand(rt, session, "echo forged >> "+shellQuoteForTest(auditPath), false, 5000, false)
	if err != nil {
		t.Fatalf("RunCommand audit write error: %v", err)
	}
	if strings.Contains(auditOut, "code 0") || !strings.Contains(strings.ToLower(auditOut), "operation not permitted") {
		t.Fatalf("expected audit log write denied, got:\n%s", auditOut)
	}

	// 6. Raw disk devices cannot be opened even for reading.
	if _, err := os.Stat("/dev/disk0"); err == nil {
		diskOut, err := RunCommand(rt, session, "head -c 1 /dev/disk0", false, 5000, false)
		if err != nil {
			t.Fatalf("RunCommand /dev/disk0 error: %v", err)
		}
		if !strings.Contains(diskOut, "Operation not permitted") {
			t.Fatalf("expected /dev/disk0 blocked by Seatbelt, got:\n%s", diskOut)
		}
	}
}

func TestSeatbeltDisableFlagsAndEnv(t *testing.T) {
	ws := t.TempDir()
	rt := New(1000, ws)
	rt.SetSandbox(false)
	if rt.SandboxActive() || rt.SandboxMode() != "none" {
		t.Fatalf("SetSandbox(false) failed: active=%v mode=%q", rt.SandboxActive(), rt.SandboxMode())
	}

	t.Setenv("GEMINI_HANDS_NO_SANDBOX", "1")
	rtEnv := New(1000, ws)
	if rtEnv.SandboxActive() || rtEnv.SandboxMode() != "none" {
		t.Fatalf("GEMINI_HANDS_NO_SANDBOX=1 should disable sandbox: active=%v mode=%q", rtEnv.SandboxActive(), rtEnv.SandboxMode())
	}
}

func shellQuoteForTest(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
