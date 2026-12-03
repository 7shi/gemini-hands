package runtime

import (
	"os"
	"path/filepath"
	"strings"
)

type bwrapMaskKind int

const (
	maskNone bwrapMaskKind = iota
	maskDir
	maskFile
)

type bwrapMask struct {
	path string
	kind bwrapMaskKind
}

func collectBwrapMasks(workspace string, denyPaths []string, statFn func(string) (os.FileInfo, error)) []bwrapMask {
	ws := Canonical(workspace)
	if statFn == nil {
		statFn = os.Stat
	}
	var out []bwrapMask
	seen := map[string]struct{}{}
	addCandidate := func(raw string) {
		p := strings.TrimSpace(raw)
		if p == "" {
			return
		}
		for _, cand := range []string{filepath.Clean(p), Canonical(p)} {
			if cand == "" || cand == "/" {
				continue
			}
			if _, ok := seen[cand]; ok {
				continue
			}
			seen[cand] = struct{}{}
			if cand == ws || Within(ws, cand) {
				continue
			}
			info, err := statFn(cand)
			if err != nil {
				continue
			}
			if info.IsDir() {
				out = append(out, bwrapMask{path: cand, kind: maskDir})
			} else {
				out = append(out, bwrapMask{path: cand, kind: maskFile})
			}
		}
	}
	for _, p := range denyPaths {
		addCandidate(p)
	}
	return out
}

func buildBwrapArgs(workspace string, masks []bwrapMask, cmdPath string, cmdArgs []string) []string {
	ws := Canonical(workspace)
	args := []string{
		"--ro-bind", "/", "/",
		"--dev", "/dev",
		"--proc", "/proc",
		"--tmpfs", "/tmp",
		"--setenv", "TMPDIR", "/tmp",
		"--bind", ws, ws,
		"--chdir", ws,
		"--die-with-parent",
	}
	for _, m := range masks {
		switch m.kind {
		case maskDir:
			args = append(args, "--tmpfs", m.path)
		case maskFile:
			args = append(args, "--ro-bind", "/dev/null", m.path)
		}
	}
	args = append(args, "--", cmdPath)
	args = append(args, cmdArgs...)
	return args
}
