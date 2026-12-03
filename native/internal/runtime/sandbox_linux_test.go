//go:build linux

package runtime

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/luckfu/gemini-hands/native/internal/guard"
)

func TestLinuxBwrapDisableEnvAndSetter(t *testing.T) {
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

func TestLinuxBwrapOrFallbackBehavior(t *testing.T) {
	ws := Canonical(t.TempDir())
	secretDir := Canonical(t.TempDir())
	secretFile := filepath.Join(secretDir, "token.txt")
	if err := os.WriteFile(secretFile, []byte("SECRET_123\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GEMINI_HANDS_HOME", secretDir)

	rt := New(5000, ws)
	t.Cleanup(func() { rt.KillAll() })
	session := rt.Session("linux-test")

	if rt.SandboxActive() {
		if rt.SandboxMode() != "bwrap" {
			t.Fatalf("expected bwrap mode, got %q", rt.SandboxMode())
		}
		// Inside workspace: destructive rm -rf subdir allowed without Confirm.
		out, err := RunCommand(rt, session, "mkdir -p sub && echo ok > sub/a && rm -rf sub", false, 5000, false)
		if err != nil || !strings.Contains(out, "code 0") {
			t.Fatalf("workspace rm -rf failed under bwrap: out=%q err=%v", out, err)
		}
		// Virtual /tmp works and isolates from host /tmp.
		tmpOut, err := RunCommand(rt, session, "echo virt > /tmp/bwrap_probe && cat /tmp/bwrap_probe", false, 5000, false)
		if err != nil || !strings.Contains(tmpOut, "virt") {
			t.Fatalf("virtual /tmp failed under bwrap: out=%q err=%v", tmpOut, err)
		}
		if _, statErr := os.Stat("/tmp/bwrap_probe"); !os.IsNotExist(statErr) {
			t.Fatalf("virtual /tmp leaked to host /tmp")
		}
		// Sensitive credential file is masked to /dev/null.
		secOut, err := RunCommand(rt, session, "cat '"+strings.ReplaceAll(secretFile, "'", `'\''`)+"'", false, 5000, false)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(secOut, "SECRET_123") {
			t.Fatalf("sensitive file readable under bwrap: %q", secOut)
		}
		return
	}

	// Graceful degradation when bwrap is unavailable or blocked by userns policy.
	if rt.SandboxMode() != "none" {
		t.Fatalf("expected none mode on fallback, got %q", rt.SandboxMode())
	}
	if err := guard.Refuse("rm -rf /", false, ws); err == nil {
		t.Fatal("expected static guard to refuse rm -rf / on fallback")
	}
}

func TestLinuxBwrapSSHReadableWriteDenied(t *testing.T) {
	if usableBwrapPath() == "" {
		t.Skip("bwrap unavailable")
	}
	home := Canonical(t.TempDir())
	t.Setenv("HOME", home)
	t.Setenv("GEMINI_HANDS_HOME", "")
	t.Setenv("GEMINI_SPACE_HOME", "")
	sshDir := filepath.Join(home, ".ssh")
	gnupg := filepath.Join(home, ".gnupg")
	if err := os.MkdirAll(sshDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(gnupg, 0o700); err != nil {
		t.Fatal(err)
	}
	configPath := filepath.Join(sshDir, "config")
	keyPath := filepath.Join(sshDir, "id_rsa")
	knownPath := filepath.Join(sshDir, "known_hosts")
	configBody := "Host 6000D\n  HostName 127.0.0.1\n  User tester\n"
	if err := os.WriteFile(configPath, []byte(configBody), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyPath, []byte("PRIVATE-KEY\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(knownPath, []byte("known\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(gnupg, "secret"), []byte("SECRET_GPG\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	rt := New(5000, home)
	t.Cleanup(func() { rt.KillAll() })
	if !rt.SandboxActive() || rt.SandboxMode() != "bwrap" {
		t.Fatalf("expected active bwrap, active=%v mode=%q", rt.SandboxActive(), rt.SandboxMode())
	}
	session := rt.Session("ssh-read")
	q := func(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }
	readCmd := strings.Join([]string{
		"cat " + q(configPath),
		"echo ---KEY---",
		"cat " + q(keyPath),
		"echo ---KNOWN---",
		"cat " + q(knownPath),
		"echo ---GPG---",
		"cat " + q(filepath.Join(gnupg, "secret")) + " || echo GPG_HIDDEN",
	}, " ; ")
	out, err := RunCommand(rt, session, readCmd, false, 5000, false)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "Host 6000D") || !strings.Contains(out, "PRIVATE-KEY") || !strings.Contains(out, "known") {
		t.Fatalf("ssh files should be readable:\n%s", out)
	}
	if strings.Contains(out, "SECRET_GPG") || !strings.Contains(out, "GPG_HIDDEN") {
		t.Fatalf("gnupg should stay masked:\n%s", out)
	}

	writeCmd := strings.Join([]string{
		"echo hack >> " + q(configPath) + " && echo WRITE_OK || echo WRITE_FAIL",
		"echo new > " + q(filepath.Join(sshDir, "evil")) + " && echo CREATE_OK || echo CREATE_FAIL",
		"echo note > " + q(filepath.Join(home, "note.txt")) + " && echo WS_OK || echo WS_FAIL",
	}, " ; ")
	writeOut, err := RunCommand(rt, session, writeCmd, false, 5000, false)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(writeOut, "WRITE_FAIL") || !strings.Contains(writeOut, "CREATE_FAIL") || !strings.Contains(writeOut, "WS_OK") {
		t.Fatalf("expected ssh writes denied and workspace writes allowed:\n%s", writeOut)
	}
	body, err := os.ReadFile(configPath)
	if err != nil || string(body) != configBody {
		t.Fatalf("ssh config changed: %q err=%v", body, err)
	}
	if _, statErr := os.Stat(filepath.Join(sshDir, "evil")); !os.IsNotExist(statErr) {
		t.Fatalf("ssh create should have failed: %v", statErr)
	}
	note, err := os.ReadFile(filepath.Join(home, "note.txt"))
	if err != nil || string(note) != "note\n" {
		t.Fatalf("workspace write failed: %q err=%v", note, err)
	}

	if _, lookErr := exec.LookPath("ssh"); lookErr == nil {
		sshOut, err := RunCommand(rt, session, "ssh -G -F "+q(configPath)+" 6000D", false, 5000, false)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(sshOut, "hostname 127.0.0.1") {
			t.Fatalf("ssh -G did not see the Host alias:\n%s", sshOut)
		}
	}
}
