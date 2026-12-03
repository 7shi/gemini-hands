//go:build linux

package runtime

import (
	"os"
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
