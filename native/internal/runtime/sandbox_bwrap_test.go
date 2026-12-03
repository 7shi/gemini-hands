package runtime

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestBuildBwrapArgsOrderAndMasking(t *testing.T) {
	base := Canonical(t.TempDir())
	ws := filepath.Join(base, "ws")
	secretDir := filepath.Join(base, "secret-dir")
	secretFile := filepath.Join(base, "secret-file")
	auditFile := filepath.Join(ws, "audit.jsonl")
	missingFile := filepath.Join(base, "does-not-exist")

	for _, dir := range []string{ws, secretDir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, f := range []string{secretFile, auditFile} {
		if err := os.WriteFile(f, []byte("x\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	masks := collectBwrapMasks(ws, []string{
		secretDir,
		secretFile,
		auditFile,
		missingFile,
		ws,   // workspace itself must never be masked
		base, // ancestor of workspace must never be masked
	}, os.Stat)

	args := buildBwrapArgs(ws, masks, "/bin/sh", []string{"-c", "echo hi"})
	joined := strings.Join(args, "\x00")

	requiredPrefix := []string{
		"--ro-bind", "/", "/",
		"--dev", "/dev",
		"--proc", "/proc",
		"--tmpfs", "/tmp",
		"--setenv", "TMPDIR", "/tmp",
		"--bind", ws, ws,
		"--chdir", ws,
		"--die-with-parent",
	}
	if len(args) < len(requiredPrefix) || !reflect.DeepEqual(args[:len(requiredPrefix)], requiredPrefix) {
		t.Fatalf("unexpected prefix:\n got: %q\nwant: %q", args, requiredPrefix)
	}

	if !strings.Contains(joined, "--tmpfs\x00"+secretDir) {
		t.Fatalf("missing dir mask for %s: %q", secretDir, args)
	}
	if !strings.Contains(joined, "--ro-bind\x00/dev/null\x00"+secretFile) {
		t.Fatalf("missing file mask for %s: %q", secretFile, args)
	}
	if !strings.Contains(joined, "--ro-bind\x00/dev/null\x00"+auditFile) {
		t.Fatalf("missing audit file mask for %s: %q", auditFile, args)
	}
	if strings.Contains(joined, missingFile) {
		t.Fatalf("nonexistent path should not be mounted: %q", args)
	}
	if strings.Contains(joined+"\x00", "--tmpfs\x00"+ws+"\x00") || strings.Contains(joined+"\x00", "--tmpfs\x00"+base+"\x00") {
		t.Fatalf("workspace or ancestor should never be masked: %q", args)
	}

	wantSuffix := []string{"--", "/bin/sh", "-c", "echo hi"}
	if len(args) < len(wantSuffix) || !reflect.DeepEqual(args[len(args)-len(wantSuffix):], wantSuffix) {
		t.Fatalf("unexpected suffix:\n got: %q\nwant: %q", args, wantSuffix)
	}
	for _, flag := range args {
		if flag == "--new-session" || flag == "--unshare-pid" {
			t.Fatalf("unexpected isolating session/pid flag %q in %q", flag, args)
		}
	}
}

func TestBuildBwrapArgsWorkspaceUnderTmp(t *testing.T) {
	ws := Canonical("/tmp/gemini-hands-ws")
	args := buildBwrapArgs(ws, nil, "/bin/sh", []string{"-c", "pwd"})

	tmpIdx := -1
	bindIdx := -1
	for i := 0; i < len(args)-1; i++ {
		if args[i] == "--tmpfs" && args[i+1] == "/tmp" && tmpIdx == -1 {
			tmpIdx = i
		}
		if args[i] == "--bind" && args[i+1] == ws && bindIdx == -1 {
			bindIdx = i
		}
	}
	if tmpIdx < 0 || bindIdx < 0 || tmpIdx >= bindIdx {
		t.Fatalf("expected --tmpfs /tmp before --bind %s, got tmpIdx=%d bindIdx=%d args=%q", ws, tmpIdx, bindIdx, args)
	}
}
