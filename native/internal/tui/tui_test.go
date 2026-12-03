package tui

import (
	"os"
	"strings"
	"testing"

	"github.com/luckfu/gemini-hands/native/internal/config"
	"github.com/luckfu/gemini-hands/native/internal/i18n"
	"github.com/luckfu/gemini-hands/native/internal/setup"
)

func TestFormMatchesPythonScreen(t *testing.T) {
	t.Setenv("GEMINI_HANDS_HOME", t.TempDir())
	t.Setenv("GEMINI_SPACE_HOME", "")
	t.Setenv("GEMINI_HANDS_LANG", "")
	i18n.Set("en")
	m := NewModel(nil, false)
	view := plain(m.View())
	for _, text := range []string{
		"Configure Gemini Hands",
		"语言 / Language",
		"中文",
		"English",
		"How others reach this machine",
		"This machine only",
		"Tailscale Funnel",
		"Cloudflare tunnel",
		"Existing public HTTPS",
		"Listen port",
		"Workspace (run_command starts here)",
		"Save and start",
		"Save only",
		"Cancel",
		"This machine is for local clients only",
		"Listening 127.0.0.1:7676",
	} {
		if !strings.Contains(view, text) {
			t.Fatalf("form missing %q\n%s", text, view)
		}
	}
	if strings.Contains(view, "HTTPS origin that already opens") {
		t.Fatal("local mode should hide the HTTPS field")
	}

	m.Key("up")
	zh := plain(m.View())
	if !strings.Contains(zh, "配置 Gemini Hands") || !strings.Contains(zh, "只给本机") || !strings.Contains(zh, "保存并启动") {
		t.Fatalf("language switch did not refresh the screen:\n%s", zh)
	}
	m.Key("down")

	m.Key("tab")
	m.Key("down")
	m.Key("down")
	m.Key("down")
	remote := plain(m.View())
	if !strings.Contains(remote, "HTTPS origin that already opens in a browser, without /mcp") {
		t.Fatalf("public mode should show the URL field:\n%s", remote)
	}
	if !strings.Contains(remote, "Gemini Hands listens on 0.0.0.0:7676") {
		t.Fatalf("public mode guide missing:\n%s", remote)
	}
	for i := 0; i < 4; i++ {
		m.Key("tab")
	}
	m.Key("enter")
	if m.Done() || !strings.Contains(plain(m.View()), "Enter an HTTPS origin that already opens in a browser") {
		t.Fatalf("empty public URL should stay on the form with an error:\n%s", plain(m.View()))
	}

	m.Key("shift+tab")
	for _, r := range "https://space.example.com" {
		m.Key(string(r))
	}
	m.Key("tab")
	m.Key("enter")
	if !m.Done() || m.Result() == nil || !m.Result().Start {
		t.Fatal("save and start should exit ready to serve")
	}
	if m.Result().Config.Connect != "public" || m.Result().Config.PublicBaseURL != "https://space.example.com" {
		t.Fatalf("saved %#v", m.Result().Config)
	}
	if !strings.Contains(m.Result().Path, "config.json") || m.Result().Token == "" {
		t.Fatalf("result path %q token %q", m.Result().Path, m.Result().Token)
	}
}

func TestSaveOnlyShowsDoneScreen(t *testing.T) {
	t.Setenv("GEMINI_HANDS_HOME", t.TempDir())
	t.Setenv("GEMINI_SPACE_HOME", "")
	i18n.Set("en")
	m := NewModel(nil, true)
	for i := 0; i < 4; i++ {
		m.Key("tab")
	}
	m.Key("right")
	m.Key("enter")
	view := plain(m.View())
	if m.Done() || !strings.Contains(view, "Start server") || !strings.Contains(view, "Done") || !strings.Contains(view, "Wrote ") {
		t.Fatalf("save only should push the done screen:\n%s", view)
	}
	m.Key("right")
	m.Key("enter")
	if !m.Done() || m.Result() == nil || m.Result().Start {
		t.Fatal("Done should exit without starting")
	}
	if m.Result().Config.Connect != "local" {
		t.Fatalf("connect %s", m.Result().Config.Connect)
	}
}

func TestHomeScreenEditsAndStarts(t *testing.T) {
	t.Setenv("GEMINI_HANDS_HOME", t.TempDir())
	t.Setenv("GEMINI_SPACE_HOME", "")
	i18n.Set("en")
	existing := &config.Config{
		Connect: "local", ListenPort: 7676, HoldMs: 45000,
		Workspace: setup.DefaultWorkspaceText(nil), Language: "en",
	}
	m := NewModel(existing, false)
	view := plain(m.View())
	if !strings.Contains(view, "Gemini Hands") || !strings.Contains(view, "Start server") || !strings.Contains(view, "Edit config") {
		t.Fatalf("home screen:\n%s", view)
	}
	if strings.Contains(view, "Listen port") || strings.Contains(view, "Save and start") {
		t.Fatal("home screen should not be the form")
	}
	m.Key("right")
	m.Key("enter")
	form := plain(m.View())
	if !strings.Contains(form, "Configure Gemini Hands") || !strings.Contains(form, "Back") {
		t.Fatalf("edit should push the form with Back:\n%s", form)
	}
	m.Key("esc")
	if plain(m.View()) == form || !strings.Contains(plain(m.View()), "Edit config") {
		t.Fatal("Back should return to the home screen")
	}
	m.Key("left")
	m.Key("enter")
	if !m.Done() || m.Result() == nil || !m.Result().Start || m.Result().Config.ListenPort != 7676 {
		t.Fatalf("start from home: %#v", m.Result())
	}
}

func TestUnknownCSIDoesNotCancelHome(t *testing.T) {
	t.Setenv("GEMINI_HANDS_HOME", t.TempDir())
	t.Setenv("GEMINI_SPACE_HOME", "")
	i18n.Set("en")
	existing := &config.Config{
		Connect: "local", ListenPort: 7676, HoldMs: 45000,
		Workspace: setup.DefaultWorkspaceText(nil), Language: "en",
	}
	m := NewModel(existing, false)
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	go func() {
		_, _ = writer.Write([]byte{0x1b, '[', 'I'})
		_ = writer.Close()
	}()
	key, err := readKey(reader)
	if err != nil {
		t.Fatal(err)
	}
	if key == "esc" {
		t.Fatalf("focus CSI decoded as cancel: %q", key)
	}
	m.Key(key)
	if m.Done() {
		t.Fatal("unknown CSI cancelled the home screen")
	}
	m.Key("esc")
	if !m.Done() || m.Result() != nil {
		t.Fatal("a real escape should still leave the home screen")
	}
}

func TestCancelExitsWithoutSaving(t *testing.T) {
	t.Setenv("GEMINI_HANDS_HOME", t.TempDir())
	i18n.Set("en")
	m := NewModel(nil, false)
	m.Key("ctrl+c")
	if !m.Done() || m.Result() != nil {
		t.Fatal("cancel should exit with no result")
	}
}

func TestUnicodeDisplayWidthAndWrap(t *testing.T) {
	if got := visibleWidth("中文abc"); got != 7 {
		t.Fatalf("expected CJK+ASCII width 7, got %d", got)
	}
	if got := visibleWidth("\033[36m╭──╮\033[0m"); got != 4 {
		t.Fatalf("expected ANSI border width 4, got %d", got)
	}
	if got := visibleWidth("\033[1m语言 / Language\033[0m"); got != 15 {
		t.Fatalf("expected styled bilingual label width 15, got %d", got)
	}

	wrappedURL := wrapPlain("https://very-long-tunnel-subdomain.trycloudflare.com/some/deep/path/to/mcp", 28)
	if len(wrappedURL) < 3 {
		t.Fatalf("expected URL to wrap onto multiple lines, got %v", wrappedURL)
	}
	for _, line := range wrappedURL {
		if w := visibleWidth(line); w > 28 {
			t.Fatalf("wrapped line width %d > 28: %q", w, line)
		}
	}

	wrappedZH := wrapPlain("配置说明：这是一个很长的中文路径 /Users/demo/文档与配置/项目目录，用于验证软换行对齐效果。", 24)
	if len(wrappedZH) < 3 {
		t.Fatalf("expected CJK paragraph to wrap, got %v", wrappedZH)
	}
	for _, line := range wrappedZH {
		if w := visibleWidth(line); w > 24 {
			t.Fatalf("wrapped CJK line width %d > 24: %q", w, line)
		}
	}
}

func TestFieldAndBoxExactAlignment(t *testing.T) {
	longPath := "/Users/demo/中文工作目录/sub-project-very-long-path-exceeding-input-box/src"
	for _, width := range []int{44, 80, 120} {
		for _, focused := range []bool{false, true} {
			for _, cur := range []int{0, len([]rune(longPath)) / 2, len([]rune(longPath))} {
				f := field(longPath, "工作目录路径", cur, focused, width)
				lines := strings.Split(f, "\n")
				if len(lines) != 3 {
					t.Fatalf("field should have 3 lines, got %d:\n%s", len(lines), f)
				}
				for i, line := range lines {
					if got := visibleWidth(line); got != width {
						t.Fatalf("field(width=%d focused=%v cur=%d) line %d visibleWidth=%d != %d\nline=%q\n%s", width, focused, cur, i, got, width, line, f)
					}
				}
			}

			emptyField := field("", "工作目录路径，比如 ~/work", 0, focused, width)
			for i, line := range strings.Split(emptyField, "\n") {
				if got := visibleWidth(line); got != width {
					t.Fatalf("empty field(width=%d focused=%v) line %d visibleWidth=%d != %d\nline=%q", width, focused, i, got, width, line)
				}
			}
		}

		b := box("监听地址 127.0.0.1:7676\n工作区：/Users/测试/很长的路径/project/gemini-hands\nGemini 网页端：https://demo.trycloudflare.com", width)
		for i, line := range strings.Split(b, "\n") {
			if got := visibleWidth(line); got != width {
				t.Fatalf("box(width=%d) line %d visibleWidth=%d != %d\nline=%q\n%s", width, i, got, width, line, b)
			}
		}
	}
}

func TestResponsiveWidthAndHeightAdaptation(t *testing.T) {
	t.Setenv("GEMINI_HANDS_HOME", t.TempDir())
	t.Setenv("GEMINI_SPACE_HOME", "")
	existing := &config.Config{
		Connect: "public", ListenPort: 7676, HoldMs: 45000,
		Workspace: "/Users/demo/工作区/project", PublicBaseURL: "https://space.example.com", Language: "zh",
	}

	assertFits := func(name string, m *Model, width, height int) {
		t.Helper()
		m.SetSize(width, height)
		view := m.View()
		lines := strings.Split(view, "\n")
		if len(lines) > height {
			t.Fatalf("%s (%dx%d): rendered %d lines > %d\n%s", name, width, height, len(lines), height, plain(view))
		}
		for i, line := range lines {
			if got := visibleWidth(line); got > width {
				t.Fatalf("%s (%dx%d): line %d width %d > %d: %q\n%s", name, width, height, i, got, width, plain(line), plain(view))
			}
		}
	}

	// Home -> Form -> Validation error -> Done across wide, standard, and narrow terminals.
	sizes := [][2]int{{120, 40}, {80, 24}, {48, 16}}
	for _, sz := range sizes {
		m := NewModel(existing, false)
		assertFits("home-zh", m, sz[0], sz[1])

		m.Key("right")
		m.Key("enter") // open form in zh
		assertFits("form-zh-public-top", m, sz[0], sz[1])

		// Focus buttons/preview (shift+tab wraps from focus 0 to focus 5) so the preview box scrolls into view.
		m.Key("shift+tab")
		assertFits("form-zh-public-bottom", m, sz[0], sz[1])

		// Check box top bar shrinks/grows dynamically with terminal width.
		_, wantContentW := layoutMetrics(sz[0])
		wantTopBar := "┌" + strings.Repeat("─", wantContentW-2) + "┐"
		if !strings.Contains(plain(m.View()), wantTopBar) {
			t.Fatalf("form (%dx%d) missing adaptive preview box width %d:\n%s", sz[0], sz[1], wantContentW, plain(m.View()))
		}

		// Tab back to focus 0 (language) and switch to en.
		m.Key("tab")
		m.Key("down")
		assertFits("form-en-public", m, sz[0], sz[1])
	}

	// Done screen fit check.
	m := NewModel(nil, true)
	for i := 0; i < 4; i++ {
		m.Key("tab")
	}
	m.Key("right")
	m.Key("enter")
	for _, sz := range sizes {
		assertFits("done-en", m, sz[0], sz[1])
	}
}

func TestShortTerminalScrollingTracksFocus(t *testing.T) {
	t.Setenv("GEMINI_HANDS_HOME", t.TempDir())
	t.Setenv("GEMINI_SPACE_HOME", "")
	i18n.Set("en")
	m := NewModel(nil, false)
	m.SetSize(80, 16)

	topView := plain(m.View())
	if !strings.Contains(topView, "Configure Gemini Hands") || !strings.Contains(topView, "Save and start") {
		t.Fatalf("short terminal must keep header and docked buttons visible:\n%s", topView)
	}
	if !strings.Contains(topView, "▼") {
		t.Fatalf("short terminal should show downward scroll indicator:\n%s", topView)
	}

	// Move to public mode so the URL field appears, then Tab down to URL & buttons.
	m.Key("tab")
	m.Key("down")
	m.Key("down")
	m.Key("down")
	for i := 0; i < 3; i++ {
		m.Key("tab")
	}
	urlView := plain(m.View())
	if !strings.Contains(urlView, "HTTPS origin that already opens in a browser") {
		t.Fatalf("scrolling should keep focused URL field visible:\n%s", urlView)
	}
	if !strings.Contains(urlView, "▲") {
		t.Fatalf("scrolled view should show upward scroll indicator:\n%s", urlView)
	}

	// Press Save with empty public URL -> error should stay visible above buttons.
	m.Key("tab")
	m.Key("enter")
	errView := plain(m.View())
	if !strings.Contains(errView, "Enter an HTTPS origin that already opens in a browser") || !strings.Contains(errView, "Save and start") {
		t.Fatalf("validation error and buttons should both be visible in short viewport:\n%s", errView)
	}
}

func TestFormatRawFrameUsesCRLFAndClears(t *testing.T) {
	frame := formatRawFrame("  line1\n  line2\n  line3")
	if !strings.HasPrefix(frame, "\033[H") {
		t.Fatalf("expected cursor-home prefix, got %q", frame)
	}
	if !strings.HasSuffix(frame, "\033[K\033[J") {
		t.Fatalf("expected clear-EOL + clear-below suffix without trailing newline, got %q", frame)
	}
	if strings.HasSuffix(frame, "\r\n\033[J") || strings.Contains(strings.ReplaceAll(frame, "\r\n", ""), "\n") {
		t.Fatalf("raw frame must never emit bare LF or trailing CRLF: %q", frame)
	}
	if count := strings.Count(frame, "\033[K\r\n"); count != 2 {
		t.Fatalf("expected 2 CRLF separators, got %d in %q", count, frame)
	}
}

func plain(view string) string {
	var b strings.Builder
	skip := false
	for _, r := range view {
		if r == '\033' {
			skip = true
			continue
		}
		if skip {
			if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') {
				skip = false
			}
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}
