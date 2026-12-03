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
	if !sandboxAvailable() {
		t.Skip("sandbox-exec unavailable (possibly nested sandbox)")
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

func TestSeatbeltVirtualHomeSSHConfigOnlyPersonalDeniedAndSandboxRO(t *testing.T) {
	if !sandboxAvailable() {
		t.Skip("sandbox-exec unavailable (possibly nested sandbox)")
	}

	fakeHome := Canonical(t.TempDir())
	ws := Canonical(t.TempDir())
	sshDir := filepath.Join(fakeHome, ".ssh")
	docsDir := filepath.Join(fakeHome, "Documents")
	customRO := filepath.Join(fakeHome, "custom-ro")
	for _, dir := range []string{sshDir, docsDir, customRO} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(fakeHome, ".gitconfig"), []byte("[user]\n\tname = ProjectedUser\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	sshCfg := filepath.Join(sshDir, "config")
	sshKnown := filepath.Join(sshDir, "known_hosts")
	sshKey := filepath.Join(sshDir, "id_ed25519")
	docsSecret := filepath.Join(docsDir, "private.txt")
	histFile := filepath.Join(fakeHome, ".zsh_history")
	customFile := filepath.Join(customRO, "setting.txt")
	for _, item := range []struct{ p, c string }{
		{sshCfg, "Host demo-host\n  HostName 10.1.1.1\n"},
		{sshKnown, "10.1.1.1 ssh-ed25519 AAAA\n"},
		{sshKey, "SSH_PRIVATE_SECRET\n"},
		{docsSecret, "DOC_SECRET\n"},
		{histFile, "export SECRET_HIST=1\n"},
		{customFile, "CUSTOM_RO_VALUE\n"},
	} {
		if err := os.WriteFile(item.p, []byte(item.c), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	t.Setenv("HOME", fakeHome)
	t.Setenv("GEMINI_HANDS_HOME", "")
	t.Setenv("GEMINI_SPACE_HOME", "")

	rt := New(5000, ws)
	rt.SetSandboxReadOnly([]string{customRO})
	session := rt.Session("a1-home")

	checkCmd := strings.Join([]string{
		"mkdir -p \"$HOME/.myapp\" && echo wrote > \"$HOME/.myapp/cfg\" && cat \"$HOME/.myapp/cfg\"",
		"git config --global user.name",
		"cat " + shellQuoteForTest(sshCfg),
		"cat " + shellQuoteForTest(sshKnown),
		"cat " + shellQuoteForTest(customFile),
		"cat " + shellQuoteForTest(sshKey) + " 2>&1 || echo KEY_BLOCKED",
		"ls " + shellQuoteForTest(sshDir) + " 2>&1 || echo SSH_LS_BLOCKED",
		"cat " + shellQuoteForTest(docsSecret) + " 2>&1 || echo DOCS_BLOCKED",
		"cat " + shellQuoteForTest(histFile) + " 2>&1 || echo HIST_BLOCKED",
		"echo bad >> " + shellQuoteForTest(sshCfg) + " 2>&1 || echo SSH_WRITE_BLOCKED",
		"echo bad >> " + shellQuoteForTest(customFile) + " 2>&1 || echo RO_WRITE_BLOCKED",
	}, " ; ")
	out, err := RunCommand(rt, session, checkCmd, false, 5000, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"wrote",
		"ProjectedUser",
		"Host demo-host",
		"10.1.1.1 ssh-ed25519 AAAA",
		"CUSTOM_RO_VALUE",
		"KEY_BLOCKED",
		"SSH_LS_BLOCKED",
		"DOCS_BLOCKED",
		"HIST_BLOCKED",
		"SSH_WRITE_BLOCKED",
		"RO_WRITE_BLOCKED",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in output:\n%s", want, out)
		}
	}
	for _, forbidden := range []string{"SSH_PRIVATE_SECRET", "DOC_SECRET", "SECRET_HIST"} {
		if strings.Contains(out, forbidden) {
			t.Fatalf("forbidden secret %q leaked in output:\n%s", forbidden, out)
		}
	}
	if _, err := os.Stat(filepath.Join(fakeHome, ".myapp")); !os.IsNotExist(err) {
		t.Fatalf("writes inside virtual HOME leaked to real home: %v", err)
	}

	vhome := rt.SandboxHome()
	if vhome == "" {
		t.Fatal("expected non-empty SandboxHome")
	}
	rt.KillAll()
	if _, err := os.Stat(vhome); !os.IsNotExist(err) {
		t.Fatalf("expected KillAll to remove SandboxHome %s, err=%v", vhome, err)
	}
}

func TestSeatbeltNestedSandboxDegradesToNone(t *testing.T) {
	if os.Getenv("GEMINI_HANDS_TEST_NESTED_SEATBELT") == "1" {
		resetSeatbeltProbe()
		ws := t.TempDir()
		rt := New(3000, ws)
		defer rt.KillAll()
		if rt.SandboxActive() || rt.SandboxMode() != "none" {
			t.Fatalf("nested sandbox must degrade to none, got active=%v mode=%q", rt.SandboxActive(), rt.SandboxMode())
		}
		out, err := RunCommand(rt, rt.Session("nested"), "echo NESTED_OK", false, 3000, false)
		if err != nil || !strings.Contains(out, "NESTED_OK") || !strings.Contains(out, "code 0") {
			t.Fatalf("degraded RunCommand failed inside nested seatbelt: out=%q err=%v", out, err)
		}
		return
	}

	if !sandboxAvailable() {
		t.Skip("outer sandbox-exec unavailable")
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(sandboxExecPath, "-p", "(version 1)\n(allow default)\n", exe, "-test.v", "-test.run", "^TestSeatbeltNestedSandboxDegradesToNone$")
	cmd.Env = append(os.Environ(), "GEMINI_HANDS_TEST_NESTED_SEATBELT=1")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("nested sandbox child failed: %v\n%s", err, string(out))
	}
	if !strings.Contains(string(out), "PASS") {
		t.Fatalf("expected nested child PASS:\n%s", string(out))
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
