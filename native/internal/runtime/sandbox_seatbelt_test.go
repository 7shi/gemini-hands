package runtime

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSeatbeltProfileA1VirtualHomeAndSSH(t *testing.T) {
	vhome := "/tmp/sb-home-123"
	canonVhome := Canonical(vhome)
	profile := seatbeltProfile(seatbeltOptions{
		Workspace:         "/work/demo",
		SandboxHome:       vhome,
		TempDirs:          []string{"/tmp"},
		DenyPaths:         []string{"/home/me/.ssh", "/home/me/.gnupg", "/home/me/Documents", "/home/me/Library/Keychains"},
		SSHMetaDirs:       []string{"/home/me/.ssh"},
		AllowReadLiterals: []string{"/home/me/.ssh/config", "/home/me/.ssh/known_hosts"},
		AllowReadSubpaths: []string{"/home/me/.custom_tool"},
		AuditDenied:       []string{"/home/me/.custom_tool/audit.jsonl"},
	})
	for _, want := range []string{
		"(deny file-write*)",
		`(subpath "/work/demo")`,
		`(subpath "` + canonVhome + `")`,
		`(deny file-write* (subpath "` + canonVhome + `/.ssh"))`,
		`(literal "/home/me/.ssh")`,
		`(literal "/home/me/.ssh/config")`,
		`(literal "/home/me/.ssh/known_hosts")`,
		`(subpath "/home/me/.custom_tool")`,
	} {
		if !strings.Contains(profile, want) {
			t.Fatalf("missing %q in profile:\n%s", want, profile)
		}
	}

	denySSHAt := strings.Index(profile, "(deny file-read* file-write*\n")
	metaAt := strings.Index(profile, "(allow file-read-metadata\n")
	allowLitAt := strings.Index(profile, "(allow file-read*\n")
	roSubAt := strings.LastIndex(profile, "(allow file-read*\n")
	auditDenyAt := strings.LastIndex(profile, "(deny file-read* file-write*\n")
	if denySSHAt < 0 || metaAt < denySSHAt || allowLitAt < metaAt || roSubAt < allowLitAt || auditDenyAt < roSubAt {
		t.Fatalf("unexpected SBPL rule ordering:\n%s", profile)
	}
	if !strings.Contains(profile[auditDenyAt:], "/home/me/.custom_tool/audit.jsonl") {
		t.Fatalf("audit denial must be in the final deny block:\n%s", profile)
	}
}

func TestPersonalDenyPathsAndSafeSSHFiles(t *testing.T) {
	home := Canonical(t.TempDir())
	sshDir := filepath.Join(home, ".ssh")
	if err := os.MkdirAll(sshDir, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"config", "known_hosts", "id_ed25519", "id_rsa"} {
		if err := os.WriteFile(filepath.Join(sshDir, name), []byte("x\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	safe := safeSSHFiles(home)
	joined := strings.Join(safe, "\n")
	if !strings.Contains(joined, filepath.Join(sshDir, "config")) || !strings.Contains(joined, filepath.Join(sshDir, "known_hosts")) {
		t.Fatalf("expected config and known_hosts in safeSSHFiles, got %v", safe)
	}
	if strings.Contains(joined, "id_ed25519") || strings.Contains(joined, "id_rsa") {
		t.Fatalf("private keys must never appear in safeSSHFiles, got %v", safe)
	}

	docsProject := filepath.Join(home, "Documents", "proj")
	denyForDocs := personalDenyPaths(home, docsProject)
	for _, p := range denyForDocs {
		if filepath.Base(p) == "Documents" {
			t.Fatalf("Documents should not be denied when workspace is inside it: %v", denyForDocs)
		}
	}
	denyForOther := personalDenyPaths(home, filepath.Join(home, "code"))
	hasDocs, hasZshHist := false, false
	for _, p := range denyForOther {
		switch filepath.Base(p) {
		case "Documents":
			hasDocs = true
		case ".zsh_history":
			hasZshHist = true
		}
	}
	if !hasDocs || !hasZshHist {
		t.Fatalf("expected Documents and .zsh_history in personalDenyPaths, got %v", denyForOther)
	}
}

func TestPrepareSandboxHomeAndEnvOverrides(t *testing.T) {
	realHome := Canonical(t.TempDir())
	if err := os.MkdirAll(filepath.Join(realHome, ".ssh"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(realHome, "go"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(realHome, ".gitconfig"), []byte("[user]\n\tname = Ada\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(realHome, ".ssh", "config"), []byte("Host demo\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(realHome, ".ssh", "id_rsa"), []byte("PRIVATE\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	vhome, err := prepareSandboxHome(realHome)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(vhome) })

	if data, err := os.ReadFile(filepath.Join(vhome, ".gitconfig")); err != nil || !strings.Contains(string(data), "Ada") {
		t.Fatalf("projected .gitconfig missing: %q %v", data, err)
	}
	if data, err := os.ReadFile(filepath.Join(vhome, ".ssh", "config")); err != nil || !strings.Contains(string(data), "Host demo") {
		t.Fatalf("projected .ssh/config missing: %q %v", data, err)
	}
	if _, err := os.Stat(filepath.Join(vhome, ".ssh", "id_rsa")); !os.IsNotExist(err) {
		t.Fatalf("private key must NOT be copied to virtual home: %v", err)
	}

	env := sandboxEnvOverrides(realHome, vhome, map[string]string{"PATH": "/usr/bin"})
	if env["HOME"] != vhome || env["XDG_CACHE_HOME"] != filepath.Join(vhome, ".cache") || env["GOPATH"] != filepath.Join(realHome, "go") {
		t.Fatalf("unexpected sandboxEnvOverrides: %#v", env)
	}
}
