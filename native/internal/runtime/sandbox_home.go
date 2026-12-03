package runtime

import (
	"io"
	"os"
	"path/filepath"
	"strings"
)

const maxProjectedConfigBytes = 256 * 1024

var (
	safeSSHFileNames  = []string{"config", "known_hosts", "known_hosts2"}
	personalHomeDirs  = []string{"Documents", "Desktop", "Downloads"}
	personalHomeFiles = []string{".zsh_history", ".bash_history", ".python_history"}
)

type projectedConfig struct {
	rel  string
	mode os.FileMode
}

var harmlessHomeConfigs = []projectedConfig{
	{rel: ".gitconfig", mode: 0o444},
	{rel: ".gitignore_global", mode: 0o444},
	{rel: filepath.Join(".config", "git", "config"), mode: 0o444},
	{rel: filepath.Join(".config", "git", "ignore"), mode: 0o444},
	{rel: filepath.Join(".config", "git", "attributes"), mode: 0o444},
	{rel: filepath.Join(".ssh", "config"), mode: 0o400},
	{rel: filepath.Join(".ssh", "known_hosts"), mode: 0o400},
	{rel: filepath.Join(".ssh", "known_hosts2"), mode: 0o400},
}

// expandSandboxPaths returns cleaned and canonical forms.
// When skipAncestors is set, workspace itself and strict ancestors of
// workspace are omitted so a workspace nested inside that directory stays writable.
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
		if skipAncestors && (p == ws || Within(ws, p)) {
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

func sshDirPaths(home string) []string {
	if strings.TrimSpace(home) == "" {
		return nil
	}
	var out []string
	seen := map[string]struct{}{}
	add := func(p string) {
		p = strings.TrimSpace(p)
		if p == "" || p == "/" || p == "." {
			return
		}
		clean := filepath.Clean(p)
		if _, ok := seen[clean]; !ok {
			seen[clean] = struct{}{}
			out = append(out, clean)
		}
		canon := Canonical(clean)
		if canon != "" && canon != "/" {
			if _, ok := seen[canon]; !ok {
				seen[canon] = struct{}{}
				out = append(out, canon)
			}
		}
	}
	ssh := filepath.Join(home, ".ssh")
	if info, err := os.Stat(ssh); err != nil || !info.IsDir() {
		return nil
	}
	add(ssh)
	if resolved, err := filepath.EvalSymlinks(ssh); err == nil {
		add(resolved)
	}
	return out
}

func safeSSHFiles(home string) []string {
	dirs := sshDirPaths(home)
	if len(dirs) == 0 {
		return nil
	}
	var out []string
	seen := map[string]struct{}{}
	addFile := func(p string) {
		clean := filepath.Clean(p)
		if _, ok := seen[clean]; !ok {
			seen[clean] = struct{}{}
			out = append(out, clean)
		}
		canon := Canonical(clean)
		if canon != "" && canon != "/" {
			if _, ok := seen[canon]; !ok {
				seen[canon] = struct{}{}
				out = append(out, canon)
			}
		}
	}
	for _, dir := range dirs {
		for _, name := range safeSSHFileNames {
			cand := filepath.Join(dir, name)
			info, err := os.Stat(cand)
			if err != nil || !info.Mode().IsRegular() {
				continue
			}
			addFile(cand)
			if resolved, rErr := filepath.EvalSymlinks(cand); rErr == nil {
				addFile(resolved)
			}
		}
	}
	return out
}

func personalDenyPaths(home, workspace string) []string {
	if strings.TrimSpace(home) == "" {
		return nil
	}
	ws := Canonical(workspace)
	var out []string
	for _, rel := range personalHomeDirs {
		cand := filepath.Join(home, rel)
		canon := Canonical(cand)
		if canon == ws || Within(ws, canon) || filepath.Clean(cand) == ws {
			continue
		}
		out = append(out, cand)
	}
	for _, rel := range personalHomeFiles {
		out = append(out, filepath.Join(home, rel))
	}
	return out
}

func prepareSandboxHome(realHome string) (string, error) {
	dir, err := os.MkdirTemp("", "gemini-hands-home-*")
	if err != nil {
		return "", err
	}
	dir = Canonical(dir)
	_ = os.Chmod(dir, 0o700)
	for _, rel := range []string{
		".config",
		filepath.Join(".config", "git"),
		".cache",
		filepath.Join(".local", "share"),
		filepath.Join(".local", "state"),
		".ssh",
	} {
		_ = os.MkdirAll(filepath.Join(dir, rel), 0o700)
	}
	if strings.TrimSpace(realHome) == "" {
		return dir, nil
	}
	for _, item := range harmlessHomeConfigs {
		src := filepath.Join(realHome, item.rel)
		info, sErr := os.Stat(src)
		if sErr != nil || !info.Mode().IsRegular() || info.Size() > maxProjectedConfigBytes {
			continue
		}
		dst := filepath.Join(dir, item.rel)
		if err := copySmallFile(src, dst, item.mode); err != nil {
			continue
		}
	}
	return dir, nil
}

func copySmallFile(src, dst string, mode os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return err
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	if _, err := io.CopyN(out, in, maxProjectedConfigBytes+1); err != nil && err != io.EOF {
		_ = out.Close()
		return err
	}
	return out.Close()
}

func sandboxEnvOverrides(realHome, vhome string, existing map[string]string) map[string]string {
	if strings.TrimSpace(vhome) == "" {
		return nil
	}
	out := map[string]string{
		"HOME":            vhome,
		"XDG_CONFIG_HOME": filepath.Join(vhome, ".config"),
		"XDG_CACHE_HOME":  filepath.Join(vhome, ".cache"),
		"XDG_DATA_HOME":   filepath.Join(vhome, ".local", "share"),
		"XDG_STATE_HOME":  filepath.Join(vhome, ".local", "state"),
	}
	setIfUnset := func(key, val string) {
		if existing != nil {
			if cur, ok := existing[key]; ok && cur != "" {
				return
			}
		}
		out[key] = val
	}
	setIfUnset("GOCACHE", filepath.Join(vhome, ".cache", "go-build"))
	setIfUnset("npm_config_cache", filepath.Join(vhome, ".cache", "npm"))
	setIfUnset("UV_CACHE_DIR", filepath.Join(vhome, ".cache", "uv"))

	if strings.TrimSpace(realHome) != "" {
		for _, toolDir := range []struct{ key, rel string }{
			{key: "GOPATH", rel: "go"},
			{key: "CARGO_HOME", rel: ".cargo"},
			{key: "RUSTUP_HOME", rel: ".rustup"},
		} {
			cand := filepath.Join(realHome, toolDir.rel)
			if info, err := os.Stat(cand); err == nil && info.IsDir() {
				setIfUnset(toolDir.key, cand)
			}
		}
	}
	return out
}

func normalizeReadOnlyPaths(paths []string) []string {
	home, _ := os.UserHomeDir()
	var out []string
	seen := map[string]struct{}{}
	for _, raw := range paths {
		p := strings.TrimSpace(raw)
		if p == "" {
			continue
		}
		if p == "~" && home != "" {
			p = home
		} else if strings.HasPrefix(p, "~/") && home != "" {
			p = filepath.Join(home, p[2:])
		}
		if !filepath.IsAbs(p) {
			if abs, err := filepath.Abs(p); err == nil {
				p = abs
			}
		}
		clean := filepath.Clean(p)
		if clean == "" || clean == "/" {
			continue
		}
		if _, ok := seen[clean]; ok {
			continue
		}
		seen[clean] = struct{}{}
		out = append(out, clean)
	}
	return out
}
