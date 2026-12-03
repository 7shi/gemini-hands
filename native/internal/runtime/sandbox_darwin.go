//go:build darwin

package runtime

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/luckfu/gemini-hands/native/internal/guard"
)

const sandboxExecPath = "/usr/bin/sandbox-exec"

func sandboxAvailable() bool {
	if os.Getenv("GEMINI_HANDS_NO_SANDBOX") == "1" {
		return false
	}
	info, err := os.Stat(sandboxExecPath)
	return err == nil && info.Mode().IsRegular() && info.Mode()&0o111 != 0
}

func sandboxName() string {
	return "seatbelt"
}

func wrapSandboxCommand(cmd *exec.Cmd, workspace string, extraDenied []string) (*exec.Cmd, error) {
	ssh, deny := partitionSSH(seatbeltSensitivePaths())
	if len(extraDenied) > 0 {
		deny = append(append([]string{}, deny...), extraDenied...)
	}
	profile := seatbeltProfile(workspace, defaultTempDirs(), deny, ssh)
	args := make([]string, 0, len(cmd.Args)+2)
	args = append(args, "-p", profile, cmd.Path)
	if len(cmd.Args) > 1 {
		args = append(args, cmd.Args[1:]...)
	}
	return exec.Command(sandboxExecPath, args...), nil
}

func defaultTempDirs() []string {
	raws := []string{"/private/tmp", os.TempDir()}
	var out []string
	seen := map[string]struct{}{}
	for _, raw := range raws {
		if strings.TrimSpace(raw) == "" {
			continue
		}
		clean := Canonical(raw)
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

func seatbeltSensitivePaths() []string {
	paths := guard.SensitiveRoots()
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		keychains := filepath.Join(home, "Library", "Keychains")
		paths = append(paths, keychains, Canonical(keychains))
	}
	return paths
}
