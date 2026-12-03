package tools

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestCapToolOutputPreservesUTF8(t *testing.T) {
	small := "hello 世界 🚀"
	if got := capToolOutput(small); got != small {
		t.Fatalf("small string modified: %q", got)
	}
	exact := strings.Repeat("x", maxToolOutputBytes)
	if got := capToolOutput(exact); got != exact {
		t.Fatalf("exact boundary string modified: len=%d", len(got))
	}

	for _, unit := range []string{"a", "中", "🚀", "a中🚀"} {
		big := strings.Repeat(unit, maxToolOutputBytes+1)
		got := capToolOutput(big)
		if len(got) > maxToolOutputBytes {
			t.Fatalf("unit %q exceeded cap: len=%d", unit, len(got))
		}
		if !utf8.ValidString(got) {
			t.Fatalf("unit %q produced invalid UTF-8", unit)
		}
		if !strings.Contains(got, "output truncated at 64 KB") {
			t.Fatalf("unit %q missing truncation notice", unit)
		}
	}
}

func TestGuideTextModes(t *testing.T) {
	if got := guideText("seatbelt"); !strings.Contains(got, "Seatbelt") || strings.Contains(got, "retried with Confirm") {
		t.Fatalf("unexpected seatbelt guide: %s", got)
	}
	if got := guideText("bwrap"); !strings.Contains(got, "bubblewrap") || !strings.Contains(got, "/tmp") || strings.Contains(got, "retried with Confirm") {
		t.Fatalf("unexpected bwrap guide: %s", got)
	}
	if got := guideText("none"); !strings.Contains(got, "Confirm") {
		t.Fatalf("unexpected fallback guide: %s", got)
	}
}
