package tui

import (
	"bufio"
	"fmt"
	"io"
	"strings"

	"github.com/luckfu/gemini-hands/native/internal/auth"
	"github.com/luckfu/gemini-hands/native/internal/config"
	"github.com/luckfu/gemini-hands/native/internal/i18n"
	"github.com/luckfu/gemini-hands/native/internal/setup"
)

// Run is the setup UI. It asks the same questions as the Python Textual screens:
// language, connection mode, port, workspace, optional HTTPS URL, then save or start.
func Run(existing *config.Config, edit bool, in io.Reader, out io.Writer) (*setup.Result, error) {
	if existing != nil {
		i18n.ApplyConfig(existing.Language)
	}
	reader := bufio.NewReader(in)
	if existing != nil && !edit {
		for {
			token, _ := auth.LoadOwnerToken()
			fmt.Fprintln(out, "Gemini Hands")
			fmt.Fprintln(out, strings.Join(setup.ClientLines(*existing), "\n"))
			fmt.Fprintln(out, i18n.TLang(existing.Language, "cli.password_label", map[string]any{"token": token}))
			fmt.Fprintln(out, i18n.TLang(existing.Language, "home.hint", nil))
			fmt.Fprintln(out, "1) "+i18n.TLang(existing.Language, "home.start", nil))
			fmt.Fprintln(out, "2) "+i18n.TLang(existing.Language, "home.edit", nil))
			choice := read(reader)
			if choice == "1" || strings.EqualFold(choice, "start") {
				return &setup.Result{Config: *existing, Start: true, Token: token, Path: config.Path()}, nil
			}
			if choice == "2" || strings.EqualFold(choice, "edit") {
				break
			}
		}
	}
	return form(existing, reader, out)
}

func form(existing *config.Config, reader *bufio.Reader, out io.Writer) (*setup.Result, error) {
	language := i18n.Current()
	connect := "local"
	port := "7676"
	workspace := "~"
	if existing != nil {
		language = existing.Language
		connect = existing.Connect
		port = fmt.Sprint(existing.ListenPort)
		if existing.Workspace != "" {
			workspace = existing.Workspace
		}
	}
	fmt.Fprintln(out, i18n.TLang(language, "form.title", nil))
	fmt.Fprintln(out, "语言 / Language: 1) 中文  2) English")
	if choice := read(reader); choice == "1" || strings.EqualFold(choice, "zh") {
		language = "zh"
	} else if choice == "2" || strings.EqualFold(choice, "en") {
		language = "en"
	}
	i18n.Set(language)
	fmt.Fprintln(out, i18n.T("form.connect", nil))
	fmt.Fprintln(out, "1) "+i18n.T("mode.local", nil))
	fmt.Fprintln(out, "2) "+i18n.T("mode.tailscale", nil))
	fmt.Fprintln(out, "3) "+i18n.T("mode.cloudflare", nil))
	fmt.Fprintln(out, "4) "+i18n.T("mode.public", nil))
	switch read(reader) {
	case "2", "tailscale":
		connect = "tailscale"
	case "3", "cloudflare":
		connect = "cloudflare"
	case "4", "public":
		connect = "public"
	case "1", "local", "":
		connect = "local"
	}
	fmt.Fprintln(out, i18n.T("form.port", nil)+" ["+port+"]")
	if text := read(reader); text != "" {
		port = text
	}
	fmt.Fprintln(out, i18n.T("form.workspace", nil)+" ["+workspace+"]")
	if text := read(reader); text != "" {
		workspace = text
	}
	public := ""
	if existing != nil {
		public = existing.PublicBaseURL
	}
	if connect != "local" {
		fmt.Fprintln(out, i18n.T("form.url", nil))
		if text := read(reader); text != "" {
			public = text
		}
	}
	fmt.Fprintln(out, setup.Preview(connect, port, public, workspace, language))
	fmt.Fprintln(out, "1) "+i18n.T("form.save_start", nil))
	fmt.Fprintln(out, "2) "+i18n.T("form.save", nil))
	fmt.Fprintln(out, "3) "+i18n.T("form.cancel", nil))
	choice := read(reader)
	if choice == "3" || strings.EqualFold(choice, "cancel") {
		return nil, nil
	}
	cfg, err := setup.FromForm(connect, port, public, workspace, language, 0)
	if err != nil {
		return nil, err
	}
	path, err := config.Write(cfg)
	if err != nil {
		return nil, err
	}
	token, created, err := auth.EnsureOwnerToken()
	if err != nil {
		return nil, err
	}
	return &setup.Result{Config: cfg, Start: choice == "1" || strings.EqualFold(choice, "start"), Created: created, Token: token, Path: path}, nil
}

func read(reader *bufio.Reader) string {
	text, _ := reader.ReadString('\n')
	return strings.TrimSpace(text)
}
