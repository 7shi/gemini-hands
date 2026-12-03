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
		out, err := RunCommand(rt, session, "mkdir -p sub && echo ok > sub/a && rm -rf sub", false, 5000, false)
		if err != nil || !strings.Contains(out, "code 0") {
			t.Fatalf("workspace rm -rf failed under bwrap: out=%q err=%v", out, err)
		}
		tmpOut, err := RunCommand(rt, session, "echo virt > /tmp/bwrap_probe && cat /tmp/bwrap_probe", false, 5000, false)
		if err != nil || !strings.Contains(tmpOut, "virt") {
			t.Fatalf("virtual /tmp failed under bwrap: out=%q err=%v", tmpOut, err)
		}
		if _, statErr := os.Stat("/tmp/bwrap_probe"); !os.IsNotExist(statErr) {
			t.Fatalf("virtual /tmp leaked to host /tmp")
		}
		secOut, err := RunCommand(rt, session, "cat '"+strings.ReplaceAll(secretFile, "'", `'\''`)+"'", false, 5000, false)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(secOut, "SECRET_123") {
			t.Fatalf("sensitive file readable under bwrap: %q", secOut)
		}
		return
	}

	if rt.SandboxMode() != "none" {
		t.Fatalf("expected none mode on fallback, got %q", rt.SandboxMode())
	}
	if err := guard.Refuse("rm -rf /", false, ws); err == nil {
		t.Fatal("expected static guard to refuse rm -rf / on fallback")
	}
}

func TestLinuxBwrapSSHConfigOnlyVirtualHomeAndSandboxRO(t *testing.T) {
	if usableBwrapPath() == "" {
		t.Skip("bwrap unavailable")
	}
	home := Canonical(t.TempDir())
	ws := Canonical(t.TempDir())
	t.Setenv("HOME", home)
	t.Setenv("GEMINI_HANDS_HOME", "")
	t.Setenv("GEMINI_SPACE_HOME", "")

	sshDir := filepath.Join(home, ".ssh")
	gnupg := filepath.Join(home, ".gnupg")
	docsDir := filepath.Join(home, "Documents")
	customRO := filepath.Join(home, ".myapp")
	for _, dir := range []string{sshDir, gnupg, docsDir, customRO} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	configPath := filepath.Join(sshDir, "config")
	keyPath := filepath.Join(sshDir, "id_rsa")
	knownPath := filepath.Join(sshDir, "known_hosts")
	docsSecret := filepath.Join(docsDir, "doc.txt")
	customFile := filepath.Join(customRO, "cfg.ini")
	configBody := "Host 6000D\n  HostName 127.0.0.1\n  User tester\n"
	for _, item := range []struct{ p, c string }{
		{configPath, configBody},
		{keyPath, "PRIVATE-KEY\n"},
		{knownPath, "known\n"},
		{filepath.Join(gnupg, "secret"), "SECRET_GPG\n"},
		{docsSecret, "SECRET_DOC\n"},
		{customFile, "CUSTOM_RO\n"},
	} {
		if err := os.WriteFile(item.p, []byte(item.c), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	rt := New(5000, ws)
	rt.SetSandboxReadOnly([]string{customRO})
	t.Cleanup(func() { rt.KillAll() })
	if !rt.SandboxActive() || rt.SandboxMode() != "bwrap" {
		t.Fatalf("expected active bwrap, active=%v mode=%q", rt.SandboxActive(), rt.SandboxMode())
	}
	session := rt.Session("ssh-a1")
	q := func(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }
	readCmd := strings.Join([]string{
		"mkdir -p \"$HOME/.app\" && echo wrote > \"$HOME/.app/f\" && cat \"$HOME/.app/f\"",
		"cat " + q(configPath),
		"cat " + q(knownPath),
		"cat " + q(customFile),
		"cat " + q(keyPath) + " || echo KEY_HIDDEN",
		"cat " + q(filepath.Join(gnupg, "secret")) + " || echo GPG_HIDDEN",
		"cat " + q(docsSecret) + " || echo DOC_HIDDEN",
	}, " ; ")
	out, err := RunCommand(rt, session, readCmd, false, 5000, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"wrote", "Host 6000D", "known", "CUSTOM_RO", "KEY_HIDDEN", "GPG_HIDDEN", "DOC_HIDDEN"} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in output:\n%s", want, out)
		}
	}
	for _, forbidden := range []string{"PRIVATE-KEY", "SECRET_GPG", "SECRET_DOC"} {
		if strings.Contains(out, forbidden) {
			t.Fatalf("forbidden secret %q leaked:\n%s", forbidden, out)
		}
	}

	writeCmd := strings.Join([]string{
		"echo hack >> " + q(configPath) + " && echo WRITE_OK || echo WRITE_FAIL",
		"echo new > " + q(filepath.Join(sshDir, "evil")) + " && echo CREATE_OK || echo CREATE_FAIL",
		"echo bad >> " + q(customFile) + " && echo RO_OK || echo RO_FAIL",
		"echo note > " + q(filepath.Join(ws, "note.txt")) + " && echo WS_OK || echo WS_FAIL",
	}, " ; ")
	writeOut, err := RunCommand(rt, session, writeCmd, false, 5000, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"WRITE_FAIL", "CREATE_FAIL", "RO_FAIL", "WS_OK"} {
		if !strings.Contains(writeOut, want) {
			t.Fatalf("missing %q in write check:\n%s", want, writeOut)
		}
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
