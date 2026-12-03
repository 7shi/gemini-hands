// Package files implements the read, write, and edit behavior of the Python tools.
package files

import (
	"bytes"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/luckfu/gemini-hands/native/internal/toolerr"
)

const (
	MaxLines      = 800
	MaxBytes      = 46_080
	MaxFileBytes  = 100 * 1024 * 1024
	MaxImageBytes = 5 * 1024 * 1024
)

var bom = []byte{0xef, 0xbb, 0xbf}

var imageMIMEs = map[string]string{
	".png":  "image/png",
	".jpg":  "image/jpeg",
	".jpeg": "image/jpeg",
	".webp": "image/webp",
	".gif":  "image/gif",
}

// Absolute requires an absolute path and cleans it without resolving symlinks.
func Absolute(raw string) (string, error) {
	if !filepath.IsAbs(raw) {
		return "", toolerr.New("Path must be an absolute path")
	}
	return filepath.Clean(raw), nil
}

// ReadFile returns numbered text, matching files.read_file.
func ReadFile(path string, startLine, endLine, byteOffset *int) (string, error) {
	if startLine != nil && *startLine < 1 {
		return "", toolerr.Newf("invalid StartLine %d: must be at least 1", *startLine)
	}
	if endLine != nil && *endLine < 1 {
		return "", toolerr.Newf("invalid EndLine %d: must be at least 1", *endLine)
	}
	if startLine != nil && endLine != nil && *startLine > *endLine {
		return "", toolerr.Newf("invalid line range: StartLine %d is greater than EndLine %d", *startLine, *endLine)
	}
	if byteOffset != nil && *byteOffset < 0 {
		return "", toolerr.Newf("invalid ByteOffset %d: must be non-negative", *byteOffset)
	}
	info, err := os.Stat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return "", toolerr.New("file does not exist")
		}
		return "", err
	}
	if info.IsDir() {
		return "", toolerr.New("path is a directory, not a file")
	}
	if !info.Mode().IsRegular() {
		return "", toolerr.New("path is not a regular file")
	}
	if info.Size() > MaxFileBytes {
		return "", toolerr.Newf("cannot read %s: file exceeds the 100 MB limit", path)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	if len(data) == 0 {
		return "File is empty", nil
	}
	head := data
	if len(head) > 8192 {
		head = head[:8192]
	}
	if bytes.IndexByte(head, 0) >= 0 {
		return fmt.Sprintf("Binary file, %d bytes. It was not inlined.", len(data)), nil
	}
	text := decodeReplace(data)
	lines := splitLines(text)
	start := 0
	if startLine != nil {
		start = *startLine - 1
	}
	end := len(lines)
	if endLine != nil {
		end = *endLine
	}
	if start > len(lines) {
		start = len(lines)
	}
	if end > len(lines) {
		end = len(lines)
	}
	if end < start {
		end = start
	}
	chosen := lines[start:end]
	limited := false
	if len(chosen) > MaxLines {
		chosen = chosen[:MaxLines]
		limited = true
	}
	firstLine := start + 1
	numbered := make([]string, len(chosen))
	for i, line := range chosen {
		numbered[i] = fmt.Sprintf("%d: %s", firstLine+i, line)
	}
	body := strings.Join(numbered, "\n")
	encoded := []byte(body)
	offset := 0
	if byteOffset != nil {
		offset = *byteOffset
	}
	if offset > 0 {
		if offset > len(encoded) {
			offset = len(encoded)
		}
		encoded = encoded[offset:]
	}
	truncated := false
	nextOffset := 0
	if len(encoded) > MaxBytes {
		trimmed := trimUTF8(encoded, MaxBytes)
		nextOffset = offset + len(trimmed)
		body = decodeReplace(trimmed)
		truncated = true
	} else if offset > 0 {
		body = decodeReplace(encoded)
	}
	var header string
	if len(chosen) > 0 {
		lastLine := firstLine + len(chosen) - 1
		header = fmt.Sprintf("Lines %d-%d of %d from %s", firstLine, lastLine, len(lines), path)
	} else {
		header = fmt.Sprintf("0 lines from %s (%d total)", path, len(lines))
	}
	nextLine := firstLine + len(chosen)
	switch {
	case truncated && limited:
		header += fmt.Sprintf(". Truncated; call read_file again with ByteOffset %d (or StartLine %d) to continue.", nextOffset, nextLine)
	case truncated:
		header += fmt.Sprintf(". Truncated; call read_file again with ByteOffset %d to continue.", nextOffset)
	case limited:
		header += fmt.Sprintf(". Truncated; call read_file again with StartLine %d to continue.", nextLine)
	}
	return header + "\n" + body, nil
}

// ReadImage returns mime and bytes when path is a supported image within the size limit.
func ReadImage(path string) (string, []byte, bool, error) {
	mime, ok := imageMIMEs[strings.ToLower(filepath.Ext(path))]
	if !ok {
		return "", nil, false, nil
	}
	info, err := os.Stat(path)
	if err != nil || info.IsDir() || !info.Mode().IsRegular() {
		return "", nil, false, nil
	}
	if info.Size() <= 0 || info.Size() > MaxImageBytes {
		return "", nil, false, nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return "", nil, false, err
	}
	if !matchesImageMagic(mime, data) {
		return "", nil, false, nil
	}
	return mime, data, true, nil
}

func matchesImageMagic(mime string, data []byte) bool {
	switch mime {
	case "image/png":
		return bytes.HasPrefix(data, []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'})
	case "image/jpeg":
		return bytes.HasPrefix(data, []byte{0xff, 0xd8, 0xff})
	case "image/gif":
		return bytes.HasPrefix(data, []byte("GIF87a")) || bytes.HasPrefix(data, []byte("GIF89a"))
	case "image/webp":
		return len(data) >= 12 && bytes.Equal(data[:4], []byte("RIFF")) && bytes.Equal(data[8:12], []byte("WEBP"))
	default:
		return false
	}
}

// WriteFile creates or replaces a regular file. Parent directories are created.
func WriteFile(path, content string, overwrite, appendFile bool) (string, error) {
	if overwrite && appendFile {
		return "", toolerr.New("Overwrite and Append cannot both be true")
	}
	info, err := ensureRegular(path)
	if err != nil {
		return "", err
	}
	if info != nil && !overwrite && !appendFile {
		return "", toolerr.New("file already exists. Set Overwrite or Append to true")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return "", err
	}
	data := []byte(content)
	if appendFile && info != nil {
		size, err := appendRegular(path, data)
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("Wrote %s (%d bytes)", path, size), nil
	}
	if err := atomicWrite(path, data, info); err != nil {
		return "", err
	}
	st, err := os.Stat(path)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("Wrote %s (%d bytes)", path, st.Size()), nil
}

// EditFile replaces exact target text. Target must match once unless replaceAll.
func EditFile(path, target, replacement string, replaceAll bool) (string, error) {
	if target == "" {
		return "", toolerr.New("Target must not be empty")
	}
	info, err := ensureRegular(path)
	if err != nil {
		return "", err
	}
	if info == nil {
		return "", toolerr.New("file does not exist")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	prefix := []byte(nil)
	body := raw
	if bytes.HasPrefix(raw, bom) {
		prefix = bom
		body = raw[len(bom):]
	}
	original, err := decodeStrict(body, path)
	if err != nil {
		return "", err
	}
	count := strings.Count(original, target)
	var updated string
	if count == 0 {
		normalized := strings.ReplaceAll(original, "\r\n", "\n")
		needle := strings.ReplaceAll(target, "\r\n", "\n")
		count = strings.Count(normalized, needle)
		if count == 0 {
			return "", toolerr.New("target was not found in the file")
		}
		if count > 1 && !replaceAll {
			return "", toolerr.Newf("target matched %d times in %s; include more surrounding context or set ReplaceAll to true", count, path)
		}
		updated = strings.ReplaceAll(normalized, needle, strings.ReplaceAll(replacement, "\r\n", "\n"))
		if strings.Contains(original, "\r\n") {
			updated = strings.ReplaceAll(updated, "\n", "\r\n")
		}
	} else {
		if count > 1 && !replaceAll {
			return "", toolerr.Newf("target matched %d times in %s; include more surrounding context or set ReplaceAll to true", count, path)
		}
		updated = strings.ReplaceAll(original, target, replacement)
	}
	if err := atomicWrite(path, append(append([]byte{}, prefix...), []byte(updated)...), info); err != nil {
		return "", err
	}
	return fmt.Sprintf("Replaced %d occurrence(s) in %s", count, path), nil
}

func atomicWrite(path string, data []byte, existing os.FileInfo) error {
	target := path
	if info, err := os.Lstat(path); err == nil && info.Mode()&os.ModeSymlink != 0 {
		if resolved, err := filepath.EvalSymlinks(path); err == nil {
			target = resolved
		} else if link, err := os.Readlink(path); err == nil {
			if !filepath.IsAbs(link) {
				link = filepath.Join(filepath.Dir(path), link)
			}
			target = filepath.Clean(link)
		}
		st, err := ensureRegular(target)
		if err != nil {
			return err
		}
		existing = st
	}
	mode := createMode(existing)
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		return err
	}
	temp, err := os.CreateTemp(filepath.Dir(target), "."+filepath.Base(target)+".*.tmp")
	if err != nil {
		return err
	}
	tempName := temp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tempName)
		}
	}()
	if _, err := temp.Write(data); err != nil {
		_ = temp.Close()
		return err
	}
	if err := temp.Sync(); err != nil {
		_ = temp.Close()
		return err
	}
	if err := temp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tempName, mode); err != nil {
		return err
	}
	if err := os.Rename(tempName, target); err != nil {
		return err
	}
	cleanup = false
	return nil
}

func ensureRegular(path string) (os.FileInfo, error) {
	info, err := os.Stat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	if info.IsDir() {
		return nil, toolerr.New("path is a directory, not a file")
	}
	if !info.Mode().IsRegular() {
		return nil, toolerr.New("path is not a regular file")
	}
	return info, nil
}

func appendRegular(path string, data []byte) (int64, error) {
	file, err := os.OpenFile(path, os.O_RDWR|os.O_APPEND, 0)
	if err != nil {
		return 0, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return 0, err
	}
	if !info.Mode().IsRegular() {
		return 0, toolerr.New("path is not a regular file")
	}
	payload := data
	if info.Size() > 0 {
		if _, err := file.Seek(info.Size()-1, io.SeekStart); err != nil {
			return 0, err
		}
		var last [1]byte
		if _, err := io.ReadFull(file, last[:]); err != nil {
			return 0, err
		}
		if last[0] != '\n' {
			payload = append([]byte{'\n'}, data...)
		}
	}
	if _, err := file.Write(payload); err != nil {
		return 0, err
	}
	info, err = file.Stat()
	if err != nil {
		return 0, err
	}
	return info.Size(), nil
}

func decodeStrict(data []byte, path string) (string, error) {
	if !utf8.Valid(data) {
		offset := 0
		for i := 0; i < len(data); {
			if data[i] < utf8.RuneSelf {
				i++
				continue
			}
			_, size := utf8.DecodeRune(data[i:])
			if size == 1 && data[i] >= utf8.RuneSelf {
				offset = i
				break
			}
			i += size
		}
		return "", toolerr.Newf(
			"%s is not valid UTF-8 (bad byte at offset %d). It was left unchanged so its encoding is not damaged. Convert it first (for example with iconv) or edit it with run_command.",
			path, offset,
		)
	}
	return string(data), nil
}

func decodeReplace(data []byte) string {
	if utf8.Valid(data) {
		return string(data)
	}
	var b strings.Builder
	for len(data) > 0 {
		r, size := utf8.DecodeRune(data)
		if r == utf8.RuneError && size == 1 {
			b.WriteRune('\uFFFD')
			data = data[1:]
			continue
		}
		b.WriteRune(r)
		data = data[size:]
	}
	return b.String()
}

func trimUTF8(data []byte, limit int) []byte {
	if limit > len(data) {
		limit = len(data)
	}
	raw := data[:limit]
	i := len(raw)
	for i > 0 && raw[i-1]&0xC0 == 0x80 {
		i--
	}
	if i > 0 {
		lead := raw[i-1]
		if lead >= 0xC0 {
			expected := 2
			if lead >= 0xE0 {
				expected = 3
			}
			if lead >= 0xF0 {
				expected = 4
			}
			if len(raw)-(i-1) < expected {
				return raw[:i-1]
			}
		}
	}
	return raw
}

func splitLines(s string) []string {
	if s == "" {
		return nil
	}
	var lines []string
	start := 0
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '\n':
			lines = append(lines, trimCR(s[start:i]))
			start = i + 1
		case '\r':
			lines = append(lines, s[start:i])
			if i+1 < len(s) && s[i+1] == '\n' {
				i++
			}
			start = i + 1
		}
	}
	if start < len(s) {
		lines = append(lines, trimCR(s[start:]))
	}
	return lines
}

func trimCR(s string) string {
	return strings.TrimSuffix(s, "\r")
}
