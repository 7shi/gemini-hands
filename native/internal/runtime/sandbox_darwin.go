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
	deny := append(seatbeltSensitivePaths(), extraDenied...)
	profile := seatbeltProfile(workspace, defaultTempDirs(), deny)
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

func seatbeltProfile(workspace string, tempDirs, denyPaths []string) string {
	ws := Canonical(workspace)
	var b strings.Builder
	b.WriteString("(version 1)\n")
	b.WriteString("(allow default)\n")
	b.WriteString("(deny file-write*)\n")
	b.WriteString("(allow file-write*\n")
	b.WriteString(`    (subpath "` + sbplString(ws) + "\")\n")

	seenAllow := map[string]struct{}{ws: {}}
	for _, dir := range tempDirs {
		if strings.TrimSpace(dir) == "" {
			continue
		}
		clean := Canonical(dir)
		if clean == "" || clean == "/" {
			continue
		}
		if _, ok := seenAllow[clean]; ok {
			continue
		}
		seenAllow[clean] = struct{}{}
		b.WriteString(`    (subpath "` + sbplString(clean) + "\")\n")
	}

	for _, lit := range []string{
		"/dev/null",
		"/dev/zero",
		"/dev/tty",
		"/dev/stdout",
		"/dev/stderr",
		"/dev/dtracehelper",
	} {
		b.WriteString(`    (literal "` + lit + "\")\n")
	}
	b.WriteString("    (subpath \"/dev/fd\"))\n")
	b.WriteString(`(deny file-write-unlink (literal "` + sbplString(ws) + "\"))\n")
	b.WriteString("(deny file-read* file-write* (regex #\"^/dev/r?disk\"))\n")

	var denyList []string
	seenDeny := map[string]struct{}{}
	addDeny := func(p string) {
		p = strings.TrimSpace(p)
		if p == "" {
			return
		}
		clean := filepath.Clean(p)
		if clean == "" || clean == "/" {
			return
		}
		if _, ok := seenDeny[clean]; !ok {
			seenDeny[clean] = struct{}{}
			denyList = append(denyList, clean)
		}
		canon := Canonical(clean)
		if canon != "" && canon != "/" {
			if _, ok := seenDeny[canon]; !ok {
				seenDeny[canon] = struct{}{}
				denyList = append(denyList, canon)
			}
		}
	}
	for _, p := range denyPaths {
		addDeny(p)
	}
	if len(denyList) > 0 {
		// Last rule wins in SBPL, so credential and audit denials stay enforced
		// even if the workspace or TMPDIR contains them.
		b.WriteString("(deny file-read* file-write*\n")
		for i, p := range denyList {
			b.WriteString(`    (subpath "` + sbplString(p) + `")`)
			if i == len(denyList)-1 {
				b.WriteString(")\n")
			} else {
				b.WriteString("\n")
			}
		}
	}
	return b.String()
}

func sbplString(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		switch r {
		case 0, '\r', '\n':
			continue
		case '\\':
			b.WriteString(`\\`)
		case '"':
			b.WriteString(`\"`)
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}
