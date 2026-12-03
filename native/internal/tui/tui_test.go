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
