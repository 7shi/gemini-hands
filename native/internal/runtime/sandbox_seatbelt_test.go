package runtime

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSeatbeltProfileSSHReadableWriteDenied(t *testing.T) {
	profile := seatbeltProfile(
		"/work/demo",
		[]string{"/tmp"},
		[]string{"/home/me/.gnupg", "/home/me/Library/Keychains"},
		[]string{"/home/me/.ssh"},
	)
	if !strings.Contains(profile, "(deny file-write*)") {
		t.Fatalf("missing default write deny:\n%s", profile)
	}
	if !strings.Contains(profile, "(subpath \"/work/demo\")") {
		t.Fatalf("missing workspace write allow:\n%s", profile)
	}
	gnupg := denyRuleBefore(profile, "/home/me/.gnupg")
	if !strings.HasPrefix(gnupg, "(deny file-read* file-write*") {
		t.Fatalf("gnupg should stay unreadable:\n%s", gnupg)
	}
	keys := denyRuleBefore(profile, "Keychains")
	if !strings.HasPrefix(keys, "(deny file-read* file-write*") {
		t.Fatalf("keychains should stay unreadable:\n%s", keys)
	}
	ssh := denyRuleBefore(profile, "/home/me/.ssh")
	if !strings.HasPrefix(ssh, "(deny file-write*") || strings.HasPrefix(ssh, "(deny file-read*") {
		t.Fatalf("ssh should deny writes only:\n%s", ssh)
	}
	allowAt := strings.Index(profile, "(allow file-write*")
	sshAt := strings.Index(profile, "/home/me/.ssh")
	if allowAt < 0 || sshAt < allowAt {
		t.Fatalf("ssh write deny must follow the workspace write allow:\n%s", profile)
	}
	readAt := strings.Index(profile, "(deny file-read* file-write*\n")
	writeOnlyAt := strings.LastIndex(profile, "(deny file-write*\n")
	if readAt < 0 || writeOnlyAt < 0 || writeOnlyAt < readAt {
		t.Fatalf("expected read/write deny then ssh write-only deny:\n%s", profile)
	}
	readBlock := profile[readAt:writeOnlyAt]
	if strings.Contains(readBlock, ".ssh") {
		t.Fatalf("ssh must not be in the read deny block:\n%s", readBlock)
	}
}

func TestSeatbeltProfileSkipsSSHAncestorOfWorkspace(t *testing.T) {
	base := Canonical(t.TempDir())
	ssh := filepath.Join(base, ".ssh")
	workspace := filepath.Join(ssh, "proj")
	if err := os.MkdirAll(workspace, 0o755); err != nil {
		t.Fatal(err)
	}
	profile := seatbeltProfile(workspace, nil, nil, []string{ssh})
	if strings.Contains(profile, `(subpath "`+ssh+`")`) {
		t.Fatalf("write-denying an ancestor of the workspace would freeze it:\n%s", profile)
	}
	inside := filepath.Join(base, "home")
	nested := filepath.Join(inside, ".ssh")
	if err := os.MkdirAll(nested, 0o755); err != nil {
		t.Fatal(err)
	}
	homeProfile := seatbeltProfile(inside, nil, []string{filepath.Join(inside, ".gnupg")}, []string{nested})
	rule := denyRuleBefore(homeProfile, nested)
	if !strings.HasPrefix(rule, "(deny file-write*") || strings.HasPrefix(rule, "(deny file-read*") {
		t.Fatalf("ssh inside the workspace should be write-only denied:\n%s", rule)
	}
}

func denyRuleBefore(profile, needle string) string {
	idx := strings.Index(profile, needle)
	if idx < 0 {
		return ""
	}
	last := strings.LastIndex(profile[:idx], "(deny ")
	if last < 0 {
		return ""
	}
	return profile[last:]
}
