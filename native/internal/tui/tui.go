// Package tui is the terminal setup screen. The layout follows the Python
// Textual app: a home screen, a form with the same fields and validation, and
// a done screen after save-only.
package tui

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"golang.org/x/term"

	"github.com/luckfu/gemini-hands/native/internal/auth"
	"github.com/luckfu/gemini-hands/native/internal/config"
	"github.com/luckfu/gemini-hands/native/internal/i18n"
	"github.com/luckfu/gemini-hands/native/internal/setup"
)

const (
	scrHome = iota
	scrForm
	scrDone
)

// Model is the setup screen. Tests drive it with Key and read View.
type Model struct {
	screens    []int
	existing   *config.Config
	language   string
	langIndex  int
	mode       int
	port       string
	workspace  string
	url        string
	cursors    [3]int
	focus      int
	button     int
	errText    string
	back       bool
	hold       int
	listenHost string
	saved      *setup.Result
	done       bool
	result     *setup.Result
}

// NewModel builds the screen the Python app would push first.
func NewModel(existing *config.Config, edit bool) *Model {
	m := &Model{existing: existing, hold: config.DefaultHold, language: i18n.Current()}
	if existing != nil {
		if existing.HoldMs != 0 {
			m.hold = existing.HoldMs
		}
		m.listenHost = existing.ListenHost
		i18n.ApplyConfig(existing.Language)
		m.language = existing.Language
	}
	if m.language != "zh" {
		m.language = "en"
	}
	if existing == nil || edit {
		m.openForm(false)
	} else {
		m.screens = []int{scrHome}
	}
	return m
}

// Run draws the setup screen on a terminal and returns the saved result.
// A cancelled screen returns nil, nil.
func Run(existing *config.Config, edit bool, in io.Reader, out io.Writer) (*setup.Result, error) {
	file, ok := in.(*os.File)
	if !ok || !term.IsTerminal(int(file.Fd())) {
		return nil, fmt.Errorf("setup UI needs a terminal")
	}
	state, err := term.MakeRaw(int(file.Fd()))
	if err != nil {
		return nil, err
	}
	defer func() { _ = term.Restore(int(file.Fd()), state) }()
	fmt.Fprint(out, "\033[?1049h\033[?25l")
	defer fmt.Fprint(out, "\033[?25h\033[?1049l")
	m := NewModel(existing, edit)
	for !m.Done() {
		fmt.Fprint(out, "\033[H\033[2J")
		fmt.Fprint(out, m.View())
		key, err := readKey(file)
		if err != nil {
			return nil, err
		}
		m.Key(key)
	}
	return m.Result(), nil
}

// Done reports that the screen has exited.
func (m *Model) Done() bool { return m.done }

// Result is nil when the user cancelled.
func (m *Model) Result() *setup.Result { return m.result }

// Key applies one key. Named keys are up, down, left, right, tab, shift+tab,
// enter, backspace, esc, and ctrl+c. Anything else is inserted into the focused field.
func (m *Model) Key(key string) {
	if m.done || key == "" {
		return
	}
	if key == "ctrl+c" {
		m.done = true
		m.result = nil
		return
	}
	switch m.top() {
	case scrHome:
		m.keyHome(key)
	case scrForm:
		m.keyForm(key)
	case scrDone:
		m.keyDone(key)
	}
}

// View renders the current screen with the Python strings and widget order.
func (m *Model) View() string {
	switch m.top() {
	case scrHome:
		return m.viewHome()
	case scrDone:
		return m.viewDone()
	default:
		return m.viewForm()
	}
}

func (m *Model) keyHome(key string) {
	switch key {
	case "tab", "right", "down":
		m.button = (m.button + 1) % 2
	case "shift+tab", "left", "up":
		m.button = (m.button + 1) % 2
	case "enter":
		if m.button == 0 {
			m.finishExisting(true)
			return
		}
		m.openForm(true)
	case "esc":
		m.done = true
		m.result = nil
	}
}

func (m *Model) keyDone(key string) {
	switch key {
	case "tab", "right", "down", "shift+tab", "left", "up":
		m.button = (m.button + 1) % 2
	case "enter":
		m.finish(m.button == 0)
	case "esc":
		m.finish(false)
	}
}

func (m *Model) keyForm(key string) {
	switch key {
	case "tab":
		m.move(1)
	case "shift+tab":
		m.move(-1)
	case "esc":
		m.goBack()
	case "up":
		if m.focus <= 1 {
			m.nudge(-1)
			return
		}
		m.move(-1)
	case "down":
		if m.focus <= 1 {
			m.nudge(1)
			return
		}
		m.move(1)
	case "left":
		if m.focus <= 1 {
			m.nudge(-1)
			return
		}
		if m.focus == 5 {
			m.button = (m.button + 2) % 3
			return
		}
		m.moveCursor(-1)
	case "right":
		if m.focus <= 1 {
			m.nudge(1)
			return
		}
		if m.focus == 5 {
			m.button = (m.button + 1) % 3
			return
		}
		m.moveCursor(1)
	case "enter":
		if m.focus == 5 {
			switch m.button {
			case 0:
				m.save(true)
			case 1:
				m.save(false)
			default:
				m.goBack()
			}
		}
	case "backspace":
		m.editField(key)
	default:
		if m.focus >= 2 && m.focus <= 4 && utf8.RuneCountInString(key) == 1 {
			m.editField(key)
		}
	}
}

func (m *Model) openForm(back bool) {
	m.back = back
	m.errText = ""
	m.focus = 0
	m.button = 0
	m.language = "en"
	m.langIndex = 1
	m.mode = 0
	m.port = setup.DefaultPortText(m.existing)
	m.workspace = setup.DefaultWorkspaceText(m.existing)
	m.url = ""
	if m.existing != nil {
		if m.existing.Language == "zh" {
			m.language = "zh"
			m.langIndex = 0
		}
		for i, mode := range setup.Modes {
			if mode == m.existing.Connect {
				m.mode = i
			}
		}
		m.url = m.existing.PublicBaseURL
	}
	m.cursors = [3]int{len([]rune(m.port)), len([]rune(m.workspace)), len([]rune(m.url))}
	i18n.Set(m.language)
	m.screens = append(m.screens, scrForm)
}

func (m *Model) goBack() {
	if m.back && len(m.screens) > 1 {
		m.screens = m.screens[:len(m.screens)-1]
		m.button = 1
		m.errText = ""
		return
	}
	m.done = true
	m.result = nil
}

func (m *Model) save(start bool) {
	cfg, err := setup.FromForm(m.modeName(), m.port, m.url, m.workspace, m.language, m.hold)
	if err != nil {
		m.errText = err.Error()
		return
	}
	cfg.ListenHost = m.listenHost
	path, err := config.Write(cfg)
	if err != nil {
		m.errText = err.Error()
		return
	}
	token, created, err := auth.EnsureOwnerToken()
	if err != nil {
		m.errText = err.Error()
		return
	}
	m.saved = &setup.Result{Config: cfg, Start: start, Created: created, Token: token, Path: path}
	m.errText = ""
	i18n.Set(m.language)
	if start {
		m.finish(true)
		return
	}
	m.button = 0
	m.screens = append(m.screens, scrDone)
}

func (m *Model) finish(start bool) {
	if m.saved == nil {
		return
	}
	r := *m.saved
	r.Start = start
	m.result = &r
	m.done = true
}

func (m *Model) finishExisting(start bool) {
	token, err := auth.LoadOwnerToken()
	if err != nil {
		token = readOwnerToken()
	}
	m.result = &setup.Result{Config: *m.existing, Start: start, Token: token, Path: config.Path()}
	m.done = true
}

func (m *Model) viewHome() string {
	lang := m.existing.Language
	var b strings.Builder
	b.WriteString(title("Gemini Hands"))
	b.WriteString("\n\n")
	b.WriteString(strings.Join(setup.ClientLines(*m.existing), "\n"))
	b.WriteString("\n\n")
	b.WriteString(i18n.TLang(lang, "cli.password_label", map[string]any{"token": readOwnerToken()}))
	b.WriteString("\n\n")
	b.WriteString(dim(i18n.TLang(lang, "home.hint", nil)))
	b.WriteString("\n\n")
	b.WriteString(button(i18n.TLang(lang, "home.start", nil), m.button == 0, true))
	b.WriteString("  ")
	b.WriteString(button(i18n.TLang(lang, "home.edit", nil), m.button == 1, false))
	b.WriteString("\n")
	return pad(b.String())
}

func (m *Model) viewDone() string {
	lang := m.saved.Config.Language
	lines := []string{
		i18n.TLang(lang, "cli.written", map[string]any{"path": m.saved.Path}),
	}
	lines = append(lines, setup.ClientLines(m.saved.Config)...)
	lines = append(lines,
		i18n.TLang(lang, "cli.password_label", map[string]any{"token": m.saved.Token}),
		i18n.TLang(lang, "cli.password_hint", nil),
	)
	var b strings.Builder
	b.WriteString(strings.Join(lines, "\n"))
	b.WriteString("\n\n")
	b.WriteString(button(i18n.TLang(lang, "done.start", nil), m.button == 0, true))
	b.WriteString("  ")
	b.WriteString(button(i18n.TLang(lang, "done.done", nil), m.button == 1, false))
	b.WriteString("\n")
	return pad(b.String())
}

func (m *Model) viewForm() string {
	lang := m.language
	remote := m.modeName() != "local"
	var b strings.Builder
	b.WriteString(title(i18n.TLang(lang, "form.title", nil)))
	b.WriteString("\n\n")
	b.WriteString("语言 / Language\n")
	b.WriteString(radio("中文", m.langIndex == 0, m.focus == 0 && m.langIndex == 0))
	b.WriteString("\n")
	b.WriteString(radio("English", m.langIndex == 1, m.focus == 0 && m.langIndex == 1))
	b.WriteString("\n\n")
	b.WriteString(i18n.TLang(lang, "form.connect", nil))
	b.WriteString("\n")
	for i, item := range setup.ModeLabels(lang) {
		b.WriteString(radio(item[1], m.mode == i, m.focus == 1 && m.mode == i))
		b.WriteString("\n")
	}
	b.WriteString("\n")
	b.WriteString(i18n.TLang(lang, "form.port", nil))
	b.WriteString("\n")
	b.WriteString(field(m.port, "", m.cursors[0], m.focus == 2))
	b.WriteString("\n")
	b.WriteString(i18n.TLang(lang, "form.workspace", nil))
	b.WriteString("\n")
	b.WriteString(field(m.workspace, i18n.TLang(lang, "form.workspace_placeholder", nil), m.cursors[1], m.focus == 3))
	b.WriteString("\n\n")
	b.WriteString(dim(m.guide()))
	b.WriteString("\n")
	if remote {
		b.WriteString("\n")
		b.WriteString(setup.URLLabel(m.modeName(), lang))
		b.WriteString("\n")
		b.WriteString(field(m.url, setup.URLPlaceholder(m.modeName(), lang), m.cursors[2], m.focus == 4))
		b.WriteString("\n")
	}
	b.WriteString("\n")
	b.WriteString(box(setup.Preview(m.modeName(), m.port, m.url, m.workspace, lang)))
	if m.errText != "" {
		b.WriteString("\n")
		b.WriteString(red(m.errText))
	}
	b.WriteString("\n\n")
	backLabel := i18n.TLang(lang, "form.cancel", nil)
	if m.back {
		backLabel = i18n.TLang(lang, "form.back", nil)
	}
	labels := []string{
		i18n.TLang(lang, "form.save_start", nil),
		i18n.TLang(lang, "form.save", nil),
		backLabel,
	}
	for i, label := range labels {
		if i > 0 {
			b.WriteString("  ")
		}
		b.WriteString(button(label, m.focus == 5 && m.button == i, i == 0))
	}
	b.WriteString("\n")
	return pad(b.String())
}

func (m *Model) guide() string {
	port := config.DefaultPort
	if n, err := strconv.Atoi(strings.TrimSpace(m.port)); err == nil {
		port = n
	}
	return setup.ModeGuide(m.modeName(), port, m.language)
}

func (m *Model) modeName() string {
	if m.mode < 0 || m.mode >= len(setup.Modes) {
		return "local"
	}
	return setup.Modes[m.mode]
}

func (m *Model) focuses() []int {
	items := []int{0, 1, 2, 3}
	if m.modeName() != "local" {
		items = append(items, 4)
	}
	return append(items, 5)
}

func (m *Model) move(delta int) {
	items := m.focuses()
	at := 0
	for i, item := range items {
		if item == m.focus {
			at = i
		}
	}
	at += delta
	if at < 0 {
		at = len(items) - 1
	}
	if at >= len(items) {
		at = 0
	}
	m.focus = items[at]
}

func (m *Model) nudge(delta int) {
	if m.focus == 0 {
		m.langIndex += delta
		if m.langIndex < 0 {
			m.langIndex = 1
		}
		if m.langIndex > 1 {
			m.langIndex = 0
		}
		if m.langIndex == 0 {
			m.language = "zh"
		} else {
			m.language = "en"
		}
		i18n.Set(m.language)
		return
	}
	m.mode += delta
	if m.mode < 0 {
		m.mode = len(setup.Modes) - 1
	}
	if m.mode >= len(setup.Modes) {
		m.mode = 0
	}
	if m.modeName() == "local" && m.focus == 4 {
		m.focus = 3
	}
}

func (m *Model) fieldIndex() int {
	switch m.focus {
	case 2:
		return 0
	case 3:
		return 1
	case 4:
		return 2
	default:
		return -1
	}
}

func (m *Model) fieldText() (string, int) {
	switch m.fieldIndex() {
	case 0:
		return m.port, 0
	case 1:
		return m.workspace, 1
	case 2:
		return m.url, 2
	default:
		return "", -1
	}
}

func (m *Model) setField(text string, slot int) {
	switch slot {
	case 0:
		m.port = text
	case 1:
		m.workspace = text
	case 2:
		m.url = text
	}
}

func (m *Model) moveCursor(delta int) {
	slot := m.fieldIndex()
	if slot < 0 {
		return
	}
	text, _ := m.fieldText()
	n := len([]rune(text))
	m.cursors[slot] += delta
	if m.cursors[slot] < 0 {
		m.cursors[slot] = 0
	}
	if m.cursors[slot] > n {
		m.cursors[slot] = n
	}
}

func (m *Model) editField(key string) {
	slot := m.fieldIndex()
	if slot < 0 {
		return
	}
	text, _ := m.fieldText()
	rs := []rune(text)
	cur := m.cursors[slot]
	if cur < 0 {
		cur = 0
	}
	if cur > len(rs) {
		cur = len(rs)
	}
	if key == "backspace" {
		if cur == 0 {
			return
		}
		rs = append(rs[:cur-1], rs[cur:]...)
		cur--
	} else {
		rs = append(rs[:cur], append([]rune(key), rs[cur:]...)...)
		cur += utf8.RuneCountInString(key)
	}
	m.setField(string(rs), slot)
	m.cursors[slot] = cur
	m.errText = ""
}

func (m *Model) top() int {
	if len(m.screens) == 0 {
		return scrForm
	}
	return m.screens[len(m.screens)-1]
}

func title(text string) string { return "\033[1m" + text + "\033[0m" }
func dim(text string) string   { return "\033[2m" + text + "\033[0m" }
func red(text string) string   { return "\033[31m" + text + "\033[0m" }

func radio(label string, on, focused bool) string {
	mark := "○"
	if on {
		mark = "◉"
	}
	prefix := "  "
	if focused {
		prefix = "> "
	}
	return prefix + mark + " " + label
}

func button(label string, focused, primary bool) string {
	text := " " + label + " "
	if focused {
		return "\033[7m" + text + "\033[0m"
	}
	if primary {
		return "\033[1m" + text + "\033[0m"
	}
	return text
}

func field(value, placeholder string, cur int, focused bool) string {
	shown := value
	muted := false
	if shown == "" {
		shown = placeholder
		muted = true
	}
	rs := []rune(shown)
	if cur < 0 {
		cur = 0
	}
	if cur > len(rs) {
		cur = len(rs)
	}
	body := string(rs)
	if focused && !muted {
		if cur >= len(rs) {
			body += "\033[7m \033[0m"
		} else {
			body = string(rs[:cur]) + "\033[7m" + string(rs[cur:cur+1]) + "\033[0m" + string(rs[cur+1:])
		}
	}
	width := 36
	padN := width - len([]rune(shown))
	if focused && !muted {
		padN--
	}
	if padN < 0 {
		padN = 0
	}
	line := "│ " + body + strings.Repeat(" ", padN) + "│"
	if muted && shown != "" {
		line = "│ " + dim(shown) + strings.Repeat(" ", padN) + "│"
	}
	bar := strings.Repeat("─", width+2)
	color := ""
	reset := ""
	if focused {
		color = "\033[36m"
		reset = "\033[0m"
	}
	return color + "╭" + bar + "╮" + reset + "\n" + line + "\n" + color + "╰" + bar + "╯" + reset
}

func box(text string) string {
	lines := strings.Split(text, "\n")
	width := 40
	for _, line := range lines {
		if n := len([]rune(line)); n+2 > width {
			width = n + 2
		}
	}
	if width > 76 {
		width = 76
	}
	bar := strings.Repeat("─", width)
	var b strings.Builder
	b.WriteString("\033[36m┌" + bar + "┐\033[0m\n")
	for _, line := range lines {
		rs := []rune(line)
		if len(rs) > width-2 {
			rs = rs[:width-2]
		}
		padN := width - 2 - len(rs)
		b.WriteString("\033[36m│\033[0m " + string(rs) + strings.Repeat(" ", padN) + "\033[36m│\033[0m\n")
	}
	b.WriteString("\033[36m└" + bar + "┘\033[0m")
	return b.String()
}

func pad(text string) string {
	lines := strings.Split(text, "\n")
	for i, line := range lines {
		if line != "" {
			lines[i] = "  " + line
		}
	}
	return "\n" + strings.Join(lines, "\n")
}

func readOwnerToken() string {
	data, err := os.ReadFile(filepath.Join(config.Dir(), "auth.json"))
	if err != nil {
		return ""
	}
	var raw map[string]any
	if json.Unmarshal(data, &raw) != nil {
		return ""
	}
	token, _ := raw["ownerToken"].(string)
	return strings.TrimSpace(token)
}

func readKey(file *os.File) (string, error) {
	var one [1]byte
	if _, err := file.Read(one[:]); err != nil {
		return "", err
	}
	b := one[0]
	switch b {
	case 3, 4:
		return "ctrl+c", nil
	case 9:
		return "tab", nil
	case 13, 10:
		return "enter", nil
	case 127, 8:
		return "backspace", nil
	case 27:
		_ = file.SetReadDeadline(time.Now().Add(30 * time.Millisecond))
		var seq [8]byte
		n, _ := io.ReadFull(file, seq[:1])
		if n == 1 && seq[0] == '[' {
			extra := make([]byte, 0, 4)
			for len(extra) < 4 {
				var nxt [1]byte
				if _, err := file.Read(nxt[:]); err != nil {
					break
				}
				extra = append(extra, nxt[0])
				if (nxt[0] >= 'A' && nxt[0] <= 'Z') || (nxt[0] >= 'a' && nxt[0] <= 'z') {
					break
				}
			}
			seqBytes := append([]byte{'['}, extra...)
			n = copy(seq[:], seqBytes)
		}
		_ = file.SetReadDeadline(time.Time{})
		if n == 0 {
			return "esc", nil
		}
		s := string(seq[:n])
		switch {
		case strings.HasSuffix(s, "A"):
			return "up", nil
		case strings.HasSuffix(s, "B"):
			return "down", nil
		case strings.HasSuffix(s, "C"):
			return "right", nil
		case strings.HasSuffix(s, "D"):
			return "left", nil
		case strings.Contains(s, "Z"):
			return "shift+tab", nil
		default:
			// Focus, mouse, and other CSI sequences are not cancel.
			return "", nil
		}
	default:
		if b < 32 {
			return "", nil
		}
		if b < 128 {
			return string(b), nil
		}
		size := 2
		switch {
		case b&0xF0 == 0xE0:
			size = 3
		case b&0xF8 == 0xF0:
			size = 4
		}
		buf := []byte{b}
		for len(buf) < size {
			var next [1]byte
			if _, err := file.Read(next[:]); err != nil {
				return "", err
			}
			buf = append(buf, next[0])
		}
		return string(buf), nil
	}
}
