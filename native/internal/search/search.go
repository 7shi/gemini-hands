// Package search implements list_dir, grep_search, and find_by_name.
package search

import (
	"bytes"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/luckfu/gemini-hands/native/internal/toolerr"
)

const (
	maxList          = 500
	maxHits          = 100
	maxGrepFileBytes = 10 * 1024 * 1024
)

var skipDirs = map[string]struct{}{
	".git": {}, "node_modules": {}, ".venv": {}, "__pycache__": {}, "dist": {},
}

// Allow reports whether a path may be visited. Nil allows everything the walk reaches.
type Allow func(path string) bool

// ListDir lists one directory. Names are sorted. Directories gain a trailing slash.
func ListDir(path string, allow Allow) (string, error) {
	info, err := os.Stat(path)
	if err != nil || !info.IsDir() {
		return "", toolerr.New("path is not a directory")
	}
	entries, err := os.ReadDir(path)
	if err != nil {
		return "", err
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
	var names []string
	for _, entry := range entries {
		full := filepath.Join(path, entry.Name())
		if allow != nil && !allow(full) {
			continue
		}
		suffix := ""
		if st, err := os.Stat(full); err == nil && st.IsDir() {
			suffix = "/"
		}
		names = append(names, entry.Name()+suffix)
	}
	shown := names
	extra := ""
	if len(names) > maxList {
		shown = names[:maxList]
		extra = fmt.Sprintf("\n... %d more entries omitted", len(names)-maxList)
	}
	return fmt.Sprintf("%d entries in %s\n%s%s", len(names), path, strings.Join(shown, "\n"), extra), nil
}

// GrepSearch searches file contents under path.
func GrepSearch(path, query string, caseInsensitive, isRegex bool, allow Allow) (string, error) {
	if query == "" {
		return "", toolerr.New("Query must not be empty")
	}
	pattern := query
	if !isRegex {
		pattern = regexp.QuoteMeta(query)
	}
	if caseInsensitive {
		pattern = "(?i)" + pattern
	}
	re, err := regexp.Compile(pattern)
	if err != nil {
		return "", toolerr.Newf("invalid regular expression: %s", err.Error())
	}
	var hits []string
	err = walk(path, false, allow, func(filePath string, info fs.FileInfo) error {
		if info.Size() > maxGrepFileBytes || info.IsDir() {
			return nil
		}
		file, err := os.Open(filePath)
		if err != nil {
			return nil
		}
		defer file.Close()
		head := make([]byte, 2048)
		n, _ := file.Read(head)
		head = head[:n]
		if bytes.IndexByte(head, 0) >= 0 {
			return nil
		}
		rest, err := io.ReadAll(file)
		if err != nil {
			return nil
		}
		raw := append(head, rest...)
		text := decodeReplace(raw)
		for number, line := range splitKeep(text) {
			if re.MatchString(line) {
				hits = append(hits, fmt.Sprintf("%s:%d:%s", filePath, number+1, clipRunes(line, 240)))
				if len(hits) >= maxHits {
					return errStop
				}
			}
		}
		return nil
	})
	if err != nil && err != errStop && err != errMissing {
		return "", err
	}
	if err == errMissing {
		return "", toolerr.New("path does not exist")
	}
	if len(hits) == 0 {
		return "No matches", nil
	}
	if len(hits) >= maxHits {
		return fmt.Sprintf("%d matches, search stopped early\n%s", len(hits), strings.Join(hits, "\n")), nil
	}
	return fmt.Sprintf("%d matches\n%s", len(hits), strings.Join(hits, "\n")), nil
}

// FindByName matches a glob against each file and directory name.
func FindByName(path, pattern string, allow Allow) (string, error) {
	if pattern == "" {
		return "", toolerr.New("Pattern must not be empty")
	}
	var found []string
	err := walk(path, true, allow, func(filePath string, info fs.FileInfo) error {
		ok, err := filepath.Match(pattern, info.Name())
		if err != nil {
			return toolerr.Newf("invalid pattern: %s", err.Error())
		}
		if ok {
			found = append(found, filePath)
			if len(found) >= maxHits {
				return errStop
			}
		}
		return nil
	})
	if err == errMissing {
		return "", toolerr.New("path does not exist")
	}
	if err != nil && err != errStop {
		return "", err
	}
	if len(found) == 0 {
		return "No matches", nil
	}
	note := ""
	if len(found) >= maxHits {
		note = " search stopped early"
	}
	return fmt.Sprintf("%d matches%s\n%s", len(found), note, strings.Join(found, "\n")), nil
}

var errStop = fmt.Errorf("stop")
var errMissing = fmt.Errorf("missing")

func walk(root string, includeDirs bool, allow Allow, visit func(string, fs.FileInfo) error) error {
	info, err := os.Stat(root)
	if err != nil {
		return errMissing
	}
	if !info.IsDir() {
		if info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
			if allow == nil || allow(root) {
				return visit(root, info)
			}
		}
		return nil
	}
	return filepath.WalkDir(root, func(current string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return nil
		}
		if current == root {
			return nil
		}
		name := entry.Name()
		if entry.IsDir() {
			if _, skip := skipDirs[name]; skip {
				return filepath.SkipDir
			}
			if allow != nil && !allow(current) {
				return filepath.SkipDir
			}
			if includeDirs {
				info, err := entry.Info()
				if err != nil {
					return nil
				}
				if err := visit(current, info); err != nil {
					return err
				}
			}
			return nil
		}
		// Symlinks to directories are names, not descended into, matching os.walk.
		if _, skip := skipDirs[name]; skip {
			return nil
		}
		if allow != nil && !allow(current) {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return nil
		}
		return visit(current, info)
	})
}

func decodeReplace(data []byte) string {
	if utf8.Valid(data) {
		return string(data)
	}
	return strings.ToValidUTF8(string(data), "\uFFFD")
}

func splitKeep(text string) []string {
	if text == "" {
		return nil
	}
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	if len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	return lines
}

func clipRunes(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	i := 0
	for count := 0; count < n && i < len(s); count++ {
		_, size := utf8.DecodeRuneInString(s[i:])
		i += size
	}
	return s[:i]
}
