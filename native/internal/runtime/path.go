package runtime

import (
	"os"
	"path/filepath"
	"strings"
)

// Canonical resolves an absolute path the way Python's Path.resolve(strict=False)
// does: existing symlinks are followed before ".." is applied, and a missing
// tail is kept under the resolved parent.
func Canonical(path string) string {
	return canonical(path, 0)
}

func canonical(path string, depth int) string {
	if depth > 40 {
		return filepath.Clean(path)
	}
	if !filepath.IsAbs(path) {
		abs, err := filepath.Abs(path)
		if err != nil {
			return filepath.Clean(path)
		}
		path = abs
	}
	vol := filepath.VolumeName(path)
	rest := path[len(vol):]
	parts := splitParts(rest)
	current := volumeRoot(vol)
	var pending []string
	for i := 0; i < len(parts); i++ {
		part := parts[i]
		if part == "" || part == "." {
			continue
		}
		if len(pending) > 0 {
			if part == ".." {
				pending = pending[:len(pending)-1]
				continue
			}
			pending = append(pending, part)
			continue
		}
		if part == ".." {
			current = parentOf(current)
			continue
		}
		next := filepath.Join(current, part)
		info, err := os.Lstat(next)
		if err != nil {
			pending = append(pending, part)
			continue
		}
		if info.Mode()&os.ModeSymlink != 0 {
			target, err := os.Readlink(next)
			if err != nil {
				pending = append(pending, part)
				continue
			}
			if !filepath.IsAbs(target) {
				target = current + string(os.PathSeparator) + target
			}
			if i+1 < len(parts) {
				target = target + string(os.PathSeparator) + strings.Join(parts[i+1:], string(os.PathSeparator))
			}
			return canonical(target, depth+1)
		}
		current = next
	}
	if len(pending) == 0 {
		return filepath.Clean(current)
	}
	all := append([]string{current}, pending...)
	return filepath.Clean(filepath.Join(all...))
}

func splitParts(rest string) []string {
	return strings.FieldsFunc(rest, func(r rune) bool { return r == os.PathSeparator || r == '/' })
}

func volumeRoot(vol string) string {
	if vol == "" {
		return string(os.PathSeparator)
	}
	return vol + string(os.PathSeparator)
}

func parentOf(p string) string {
	trimmed := strings.TrimRight(p, string(os.PathSeparator))
	if trimmed == "" || trimmed == filepath.VolumeName(p) {
		return volumeRoot(filepath.VolumeName(p))
	}
	i := strings.LastIndex(trimmed, string(os.PathSeparator))
	if i < 0 {
		return trimmed
	}
	if i == 0 {
		return string(os.PathSeparator)
	}
	return trimmed[:i]
}

// Within reports whether path is inside parent. Equal paths are not within.
func Within(path, parent string) bool {
	rel, err := filepath.Rel(parent, path)
	if err != nil {
		return false
	}
	if rel == "." {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(os.PathSeparator))
}
