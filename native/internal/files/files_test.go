package files

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestWriteReadEditRoundTrip(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "note.txt")
	if _, err := WriteFile(path, "alpha\n", false, false); err != nil {
		t.Fatal(err)
	}
	text, err := ReadFile(path, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text, "alpha") {
		t.Fatalf("read: %s", text)
	}
	if _, err := EditFile(path, "alpha", "beta", false); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "beta\n" {
		t.Fatalf("edited: %q", got)
	}
}

func TestWriteRefusesExistingUntilOverwrite(t *testing.T) {
	path := filepath.Join(t.TempDir(), "note.txt")
	if _, err := WriteFile(path, "one", false, false); err != nil {
		t.Fatal(err)
	}
	if _, err := WriteFile(path, "two", false, false); err == nil {
		t.Fatal("expected overwrite refusal")
	}
	if _, err := WriteFile(path, "two", true, false); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(path)
	if err != nil || string(got) != "two" {
		t.Fatalf("got %q err %v", got, err)
	}
}

func TestAbsoluteRejectsRelative(t *testing.T) {
	if _, err := Absolute("note.txt"); err == nil {
		t.Fatal("relative path should fail")
	}
}

func TestReadTruncatesOnUTF8Boundary(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cjk.txt")
	if err := os.WriteFile(path, []byte("a"+strings.Repeat("中", 16000)), 0o644); err != nil {
		t.Fatal(err)
	}
	out, err := ReadFile(path, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, "Truncated") {
		t.Fatalf("expected truncation: %s", out[:80])
	}
	if strings.Contains(out, "\uFFFD") {
		t.Fatal("truncation split a character")
	}
}

func TestEditPreservesBOMAndRejectsInvalidUTF8(t *testing.T) {
	dir := t.TempDir()
	bomPath := filepath.Join(dir, "bom.txt")
	if err := os.WriteFile(bomPath, append([]byte{0xef, 0xbb, 0xbf}, []byte("hello\r\nworld\r\n")...), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := EditFile(bomPath, "hello", "hi", false); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(bomPath)
	if err != nil {
		t.Fatal(err)
	}
	want := append([]byte{0xef, 0xbb, 0xbf}, []byte("hi\r\nworld\r\n")...)
	if string(got) != string(want) {
		t.Fatalf("bom file: %q", got)
	}
	bad := filepath.Join(dir, "bad.bin")
	original := []byte{0xff, 0xfe, 'h', 'e', 'l', 'l', 'o'}
	if err := os.WriteFile(bad, original, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := EditFile(bad, "hello", "hi", false); err == nil {
		t.Fatal("invalid utf-8 should be refused")
	}
	got, err = os.ReadFile(bad)
	if err != nil || string(got) != string(original) {
		t.Fatalf("file changed: %q", got)
	}
}

func TestReadImageMagic(t *testing.T) {
	dir := t.TempDir()
	png := filepath.Join(dir, "dot.png")
	data := []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 0, 0, 0, 0}
	if err := os.WriteFile(png, data, 0o644); err != nil {
		t.Fatal(err)
	}
	mime, got, ok, err := ReadImage(png)
	if err != nil || !ok || mime != "image/png" || string(got) != string(data) {
		t.Fatalf("png: mime %s ok %v err %v", mime, ok, err)
	}
	text := filepath.Join(dir, "note.txt")
	if err := os.WriteFile(text, []byte("hi"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, _, ok, err := ReadImage(text); err != nil || ok {
		t.Fatalf("text file looked like an image: %v %v", ok, err)
	}
}

func TestReadFileByteOffsetPagination(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "long-single-line.txt")
	content := strings.Repeat("abc中🚀", 8000) // > 80 KB in one line, multi-byte UTF-8
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	offsetRe := regexp.MustCompile(`ByteOffset (\d+)`)
	var rebuilt strings.Builder
	var nextOffset *int
	chunks := 0
	for {
		out, err := ReadFile(path, nil, nil, nextOffset)
		if err != nil {
			t.Fatal(err)
		}
		if !utf8.ValidString(out) || strings.Contains(out, "\uFFFD") {
			t.Fatalf("chunk %d invalid utf8", chunks)
		}
		nl := strings.IndexByte(out, '\n')
		if nl < 0 {
			t.Fatalf("missing header newline: %q", out)
		}
		header := out[:nl]
		rebuilt.WriteString(out[nl+1:])
		chunks++
		if chunks > 10 {
			t.Fatalf("too many chunks (%d), header=%q", chunks, header)
		}
		m := offsetRe.FindStringSubmatch(header)
		if m == nil {
			break
		}
		n, err := strconv.Atoi(m[1])
		if err != nil {
			t.Fatal(err)
		}
		nextOffset = &n
	}
	if chunks < 2 {
		t.Fatalf("expected >= 2 chunks, got %d", chunks)
	}
	if rebuilt.String() != "1: "+content {
		t.Fatalf("reconstructed mismatch: got len %d, want len %d", rebuilt.Len(), len("1: "+content))
	}

	manyLines := filepath.Join(dir, "many-lines.txt")
	var lb strings.Builder
	for i := 1; i <= 805; i++ {
		fmt.Fprintf(&lb, "line-%d\n", i)
	}
	if err := os.WriteFile(manyLines, []byte(lb.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	outLines, err := ReadFile(manyLines, nil, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(outLines, "StartLine 801") {
		t.Fatalf("expected StartLine 801 hint in header: %s", strings.SplitN(outLines, "\n", 2)[0])
	}
}
