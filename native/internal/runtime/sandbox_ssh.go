package runtime

import (
	"os"
	"path/filepath"
	"strings"
)

// partitionSSH splits paths into the user's ~/.ssh (readable, not writable)
// and every other path (fully masked). ~/.ssh stays on the command-guard
// sensitive list. Only this sandbox split changes.
func partitionSSH(paths []string) (ssh, other []string) {
	for _, p := range paths {
		if isSSHReadOnlyPath(p) {
			ssh = append(ssh, p)
		} else {
			other = append(other, p)
		}
	}
	return ssh, other
}

func sshPathKeys() map[string]struct{} {
	keys := map[string]struct{}{}
	add := func(p string) {
		if p == "" || p == "/" || p == "." {
			return
		}
		keys[p] = struct{}{}
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return keys
	}
	ssh := filepath.Join(home, ".ssh")
	add(filepath.Clean(ssh))
	add(Canonical(ssh))
	if resolved, err := filepath.EvalSymlinks(ssh); err == nil {
		add(filepath.Clean(resolved))
		add(Canonical(resolved))
	}
	return keys
}

func isSSHReadOnlyPath(path string) bool {
	keys := sshPathKeys()
	if len(keys) == 0 {
		return false
	}
	clean := filepath.Clean(strings.TrimSpace(path))
	if _, ok := keys[clean]; ok {
		return true
	}
	if canon := Canonical(clean); canon != "" {
		if _, ok := keys[canon]; ok {
			return true
		}
	}
	resolved, err := filepath.EvalSymlinks(clean)
	if err != nil {
		return false
	}
	if _, ok := keys[filepath.Clean(resolved)]; ok {
		return true
	}
	_, ok := keys[Canonical(resolved)]
	return ok
}

// expandSandboxPaths returns cleaned and canonical forms.
// When skipAncestors is set, strict ancestors of workspace are omitted so a
// workspace nested inside ~/.ssh stays writable. The rest of ~/.ssh is already
// read-only via the root bind (bwrap) or the default write deny (Seatbelt).
func expandSandboxPaths(paths []string, workspace string, skipAncestors bool) []string {
	ws := Canonical(workspace)
	var out []string
	seen := map[string]struct{}{}
	add := func(p string) {
		if p == "" || p == "/" {
			return
		}
		if _, ok := seen[p]; ok {
			return
		}
		if skipAncestors && Within(ws, p) {
			return
		}
		seen[p] = struct{}{}
		out = append(out, p)
	}
	for _, raw := range paths {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			continue
		}
		clean := filepath.Clean(raw)
		if clean == "" || clean == "/" {
			continue
		}
		add(clean)
		add(Canonical(clean))
	}
	return out
}
