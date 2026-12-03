//go:build unix

package runtime

import (
	"os"
	"strings"
	"testing"
)

func TestMergePathsMinimalVsCustom(t *testing.T) {
	if !isMinimalSystemPath("") || !isMinimalSystemPath("/usr/bin:/bin:/usr/sbin:/sbin") {
		t.Fatal("expected minimal system PATH to be recognized")
	}
	if isMinimalSystemPath("/opt/homebrew/bin:/usr/bin:/bin") {
		t.Fatal("PATH with homebrew should not be treated as minimal")
	}

	minimalMerged := mergePaths(
		"/usr/bin:/bin",
		[]string{"/opt/homebrew/bin", "/bin", "/Users/test/.local/bin"},
		[]string{"/usr/local/bin", "/opt/homebrew/bin"},
	)
	wantMinimal := strings.Join([]string{"/opt/homebrew/bin", "/bin", "/Users/test/.local/bin", "/usr/bin", "/usr/local/bin"}, string(os.PathListSeparator))
	if minimalMerged != wantMinimal {
		t.Fatalf("minimal merge:\ngot:  %s\nwant: %s", minimalMerged, wantMinimal)
	}

	customMerged := mergePaths(
		"/custom/bin:/usr/bin",
		[]string{"/opt/homebrew/bin", "/usr/bin"},
		[]string{"/usr/local/bin"},
	)
	wantCustom := strings.Join([]string{"/custom/bin", "/usr/bin", "/opt/homebrew/bin", "/usr/local/bin"}, string(os.PathListSeparator))
	if customMerged != wantCustom {
		t.Fatalf("custom merge:\ngot:  %s\nwant: %s", customMerged, wantCustom)
	}

	got := extractMarkedPath("motd banner\n" + pathMarker + "/opt/homebrew/bin:/usr/bin" + pathMarker + "\ntrailing")
	if got != "/opt/homebrew/bin:/usr/bin" {
		t.Fatalf("extractMarkedPath got %q", got)
	}
	if extractMarkedPath("only one marker "+pathMarker+"/bin") != "" {
		t.Fatal("incomplete marker should return empty")
	}
}
