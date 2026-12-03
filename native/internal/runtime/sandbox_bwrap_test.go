package runtime

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/luckfu/gemini-hands/native/internal/guard"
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

func TestBwrapSSHReadableOtherCredentialsMasked(t *testing.T) {
	base := Canonical(t.TempDir())
	home := filepath.Join(base, "home")
	keys := filepath.Join(base, "real-keys")
	ssh := filepath.Join(home, ".ssh")
	gnupg := filepath.Join(home, ".gnupg")
	for _, dir := range []string{home, keys, gnupg} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(keys, ssh); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(keys, "config"), []byte("Host 6000D\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(keys, "id_rsa"), []byte("PRIVATE-KEY\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	audit := filepath.Join(keys, "audit.jsonl")
	if err := os.WriteFile(audit, []byte("AUDIT_SECRET\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(gnupg, "secret"), []byte("SECRET_GPG\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("GEMINI_HANDS_HOME", "")
	t.Setenv("GEMINI_SPACE_HOME", "")

	if !guard.IsSensitive(filepath.Join(home, ".ssh", "id_rsa")) {
		t.Fatal("command guard must still treat ~/.ssh as sensitive")
	}
	sshPaths, masked := partitionSSH([]string{ssh, keys, gnupg, filepath.Join(home, ".aws"), audit})
	for _, p := range sshPaths {
		if !isSSHReadOnlyPath(p) {
			t.Fatalf("non-ssh path in read-only set: %s", p)
		}
	}
	for _, p := range masked {
		if isSSHReadOnlyPath(p) || filepath.Base(p) == ".ssh" {
			t.Fatalf("ssh path still fully masked: %s", p)
		}
	}
	var sawGnupg bool
	for _, p := range masked {
		if filepath.Base(p) == ".gnupg" {
			sawGnupg = true
		}
	}
	if !sawGnupg {
		t.Fatalf("expected .gnupg to stay masked: %v", masked)
	}

	readOnly := collectBwrapReadOnly(home, sshPaths, os.Stat)
	full := collectBwrapMasks(home, masked, os.Stat)
	args := buildBwrapArgs(home, append(append([]bwrapMask{}, readOnly...), full...), "/bin/sh", []string{"-c", "true"})
	joined := strings.Join(args, "\x00")
	keyDir := Canonical(keys)
	if !strings.Contains(joined, "--ro-bind\x00"+keyDir+"\x00"+keyDir) {
		t.Fatalf("ssh target should be a read-only bind: %q", args)
	}
	if strings.Contains(joined, "--tmpfs\x00"+keyDir) || strings.Contains(joined, "--tmpfs\x00"+ssh) {
		t.Fatalf("ssh should not be tmpfs-masked: %q", args)
	}
	if !strings.Contains(joined, "--tmpfs\x00"+Canonical(gnupg)) {
		t.Fatalf("gnupg should still be masked: %q", args)
	}
	if !strings.Contains(joined, "--ro-bind\x00/dev/null\x00"+Canonical(audit)) {
		t.Fatalf("audit file inside ssh should stay masked: %q", args)
	}
	roAt := strings.Index(joined, "--ro-bind\x00"+keyDir+"\x00"+keyDir)
	auditAt := strings.Index(joined, "--ro-bind\x00/dev/null\x00"+Canonical(audit))
	bindAt := strings.Index(joined, "--bind\x00"+home)
	if bindAt < 0 || roAt < 0 || auditAt < 0 || bindAt > roAt || roAt > auditAt {
		t.Fatalf("expected workspace bind, then ssh ro-bind, then audit mask; args=%q", args)
	}
}

func TestPartitionSSHUsesSensitiveRoots(t *testing.T) {
	home := Canonical(t.TempDir())
	t.Setenv("HOME", home)
	t.Setenv("GEMINI_HANDS_HOME", "")
	t.Setenv("GEMINI_SPACE_HOME", "")
	sshPaths, masked := partitionSSH(guard.SensitiveRoots())
	if len(sshPaths) == 0 {
		t.Fatal("expected ~/.ssh among read-only sandbox paths")
	}
	for _, p := range masked {
		if filepath.Base(p) == ".ssh" || isSSHReadOnlyPath(p) {
			t.Fatalf("ssh path left in the full mask list: %s", p)
		}
	}
	found := false
	for _, p := range masked {
		if filepath.Base(p) == ".gnupg" {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected .gnupg to stay masked: %v", masked)
	}
	if !guard.IsSensitive(filepath.Join(home, ".ssh", "id_rsa")) {
		t.Fatal("removing the sandbox read deny must not remove the command-guard check")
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
