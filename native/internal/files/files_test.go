package files

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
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
