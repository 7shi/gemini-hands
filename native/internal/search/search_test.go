package search

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSearchSkipsVendorDirectories(t *testing.T) {
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "src"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "src", "app.py"), []byte("needle = 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, "node_modules"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "node_modules", "app.py"), []byte("needle = 2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	listing, err := ListDir(root, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(listing, "src/") {
		t.Fatalf("listing: %s", listing)
	}
	found, err := GrepSearch(root, "needle", false, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(found, filepath.Join("src", "app.py")) || strings.Contains(found, "node_modules") {
		t.Fatalf("grep: %s", found)
	}
	names, err := FindByName(root, "*.py", nil)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(names, filepath.Join("src", "app.py")) || strings.Contains(names, "node_modules") {
		t.Fatalf("find: %s", names)
	}
}

func TestGrepRejectsABadPattern(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "small.txt"), []byte("needle\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := GrepSearch(root, "[unclosed", false, true, nil); err == nil {
		t.Fatal("invalid regex should fail")
	}
	if _, err := GrepSearch(root, "", false, false, nil); err == nil {
		t.Fatal("empty query should fail")
	}
}
