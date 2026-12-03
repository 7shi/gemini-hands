// Package tui is the terminal setup screen. The layout follows the Python
// Textual app: a home screen, a form with the same fields and validation, and
// a done screen after save-only.
package tui

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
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
	screens      []int
	existing     *config.Config
	language     string
	langIndex    int
	mode         int
	port         string
	workspace    string
	url          string
	cursors      [3]int
	focus        int
	button       int
	errText      string
	back         bool
	hold         int
	listenHost   string
	saved        *setup.Result
	done         bool
	result       *setup.Result
	width        int
	height       int
	scrollTop    int
	scrollManual bool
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
	sizeFD := int(file.Fd())
	if outFile, ok := out.(*os.File); ok && term.IsTerminal(int(outFile.Fd())) {
		sizeFD = int(outFile.Fd())
	}
	state, err := term.MakeRaw(int(file.Fd()))
	if err != nil {
		return nil, err
	}
	defer func() { _ = term.Restore(int(file.Fd()), state) }()
	_, _ = io.WriteString(out, "\033[?1049h\033[?25l\033[2J\033[H")
	defer func() { _, _ = io.WriteString(out, "\033[0m\033[?25h\033[?1049l") }()

	m := NewModel(existing, edit)
	w, h := readTermSize(sizeFD)
	m.SetSize(w, h)

	resizeCh, stopResize := watchResize(sizeFD)
	defer stopResize()

	reqRead := make(chan struct{}, 1)
	keyCh := make(chan string, 1)
	errCh := make(chan error, 1)
	doneCh := make(chan struct{})
	defer close(doneCh)

	go func() {
		for {
			select {
			case <-doneCh:
				return
			case <-reqRead:
			}
			key, err := readKey(file)
			if err != nil {
				select {
				case errCh <- err:
				case <-doneCh:
				}
				return
			}
			select {
			case keyCh <- key:
			case <-doneCh:
				return
			}
		}
	}()

	reqRead <- struct{}{}
	dirty := true
	for !m.Done() {
		if dirty {
			_, _ = io.WriteString(out, formatRawFrame(m.View()))
			dirty = false
		}
		select {
		case <-resizeCh:
			nw, nh := readTermSize(sizeFD)
			if nw != m.width || nh != m.height {
				m.SetSize(nw, nh)
				dirty = true
			}
		case err := <-errCh:
			return nil, err
		case key := <-keyCh:
			if key != "" {
				m.Key(key)
				dirty = true
			}
			if !m.Done() {
				select {
				case reqRead <- struct{}{}:
				default:
				}
			}
		}
	}
	return m.Result(), nil
}

func readTermSize(fd int) (int, int) {
	w, h, err := term.GetSize(fd)
	if err == nil && w > 0 && h > 0 {
		return w, h
	}
	return 80, 24
}

// SetSize updates the viewport width and height used by View.
// Non-positive dimensions reset that axis to automatic/unsized behavior.
func (m *Model) SetSize(width, height int) {
	if width < 0 {
		width = 0
	}
	if height < 0 {
		height = 0
	}
	m.width = width
	m.height = height
	m.scrollManual = false
}

// Size returns the configured viewport width and height.
func (m *Model) Size() (int, int) {
	return m.width, m.height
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
		m.scrollManual = false
	case "shift+tab", "left", "up":
		m.button = (m.button + 1) % 2
		m.scrollManual = false
	case "pgup":
		m.scrollPage(-5)
	case "pgdown":
		m.scrollPage(5)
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
		m.scrollManual = false
	case "pgup":
		m.scrollPage(-5)
	case "pgdown":
		m.scrollPage(5)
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
	case "pgup":
		m.scrollPage(-5)
	case "pgdown":
		m.scrollPage(5)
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
			m.scrollManual = false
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
			m.scrollManual = false
			return
		}
		m.moveCursor(1)
	case "home":
		m.setCursorEdge(true)
	case "end":
		m.setCursorEdge(false)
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
	case "backspace", "delete":
		m.editField(key)
	default:
		if m.focus >= 2 && m.focus <= 4 && utf8.RuneCountInString(key) == 1 {
			m.editField(key)
		}
	}
}

func (m *Model) scrollPage(delta int) {
	m.scrollManual = true
	m.scrollTop += delta
	if m.scrollTop < 0 {
		m.scrollTop = 0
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
	m.scrollTop = 0
	m.scrollManual = false
	i18n.Set(m.language)
	m.screens = append(m.screens, scrForm)
}

func (m *Model) goBack() {
	m.scrollTop = 0
	m.scrollManual = false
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
		m.scrollManual = false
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
	m.scrollTop = 0
	m.scrollManual = false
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
	_, contentWidth := layoutMetrics(m.width)

	header := styleLines(wrapPlain("Gemini Hands", contentWidth), "\033[1m", "\033[0m")

	var body []string
	body = append(body, wrapPlain(strings.Join(setup.ClientLines(*m.existing), "\n"), contentWidth)...)
	body = append(body, "")
	body = append(body, wrapPlain(i18n.TLang(lang, "cli.password_label", map[string]any{"token": readOwnerToken()}), contentWidth)...)
	body = append(body, "")
	body = append(body, styleLines(wrapPlain(i18n.TLang(lang, "home.hint", nil), contentWidth), "\033[2m", "\033[0m")...)

	footer := buttonLines([]string{
		i18n.TLang(lang, "home.start", nil),
		i18n.TLang(lang, "home.edit", nil),
	}, m.button, 0, contentWidth)

	return composeScreen(m.width, m.height, header, body, footer, &m.scrollTop, 0, len(body), m.scrollManual)
}

func (m *Model) viewDone() string {
	lang := m.saved.Config.Language
	_, contentWidth := layoutMetrics(m.width)

	lines := []string{
		i18n.TLang(lang, "cli.written", map[string]any{"path": m.saved.Path}),
	}
	lines = append(lines, setup.ClientLines(m.saved.Config)...)
	lines = append(lines,
		i18n.TLang(lang, "cli.password_label", map[string]any{"token": m.saved.Token}),
		i18n.TLang(lang, "cli.password_hint", nil),
	)

	body := wrapPlain(strings.Join(lines, "\n"), contentWidth)
	footer := buttonLines([]string{
		i18n.TLang(lang, "done.start", nil),
		i18n.TLang(lang, "done.done", nil),
	}, m.button, 0, contentWidth)

	return composeScreen(m.width, m.height, nil, body, footer, &m.scrollTop, 0, len(body), m.scrollManual)
}

func (m *Model) viewForm() string {
	lang := m.language
	remote := m.modeName() != "local"
	_, contentWidth := layoutMetrics(m.width)

	header := styleLines(wrapPlain(i18n.TLang(lang, "form.title", nil), contentWidth), "\033[1m", "\033[0m")

	var body []string
	var secStart [6]int
	var secEnd [6]int

	secStart[0] = len(body)
	body = append(body, wrapPlain("语言 / Language", contentWidth)...)
	body = append(body, radioLines("中文", m.langIndex == 0, m.focus == 0 && m.langIndex == 0, contentWidth)...)
	body = append(body, radioLines("English", m.langIndex == 1, m.focus == 0 && m.langIndex == 1, contentWidth)...)
	secEnd[0] = len(body)
	body = append(body, "")

	secStart[1] = len(body)
	body = append(body, wrapPlain(i18n.TLang(lang, "form.connect", nil), contentWidth)...)
	for i, item := range setup.ModeLabels(lang) {
		body = append(body, radioLines(item[1], m.mode == i, m.focus == 1 && m.mode == i, contentWidth)...)
	}
	secEnd[1] = len(body)
	body = append(body, "")

	secStart[2] = len(body)
	body = append(body, wrapPlain(i18n.TLang(lang, "form.port", nil), contentWidth)...)
	body = append(body, strings.Split(field(m.port, "", m.cursors[0], m.focus == 2, contentWidth), "\n")...)
	secEnd[2] = len(body)

	secStart[3] = len(body)
	body = append(body, wrapPlain(i18n.TLang(lang, "form.workspace", nil), contentWidth)...)
	body = append(body, strings.Split(field(m.workspace, i18n.TLang(lang, "form.workspace_placeholder", nil), m.cursors[1], m.focus == 3, contentWidth), "\n")...)
	secEnd[3] = len(body)
	body = append(body, "")
	body = append(body, styleLines(wrapPlain(m.guide(), contentWidth), "\033[2m", "\033[0m")...)

	if remote {
		body = append(body, "")
		secStart[4] = len(body)
		body = append(body, wrapPlain(setup.URLLabel(m.modeName(), lang), contentWidth)...)
		body = append(body, strings.Split(field(m.url, setup.URLPlaceholder(m.modeName(), lang), m.cursors[2], m.focus == 4, contentWidth), "\n")...)
		secEnd[4] = len(body)
	}

	body = append(body, "")
	previewStart := len(body)
	body = append(body, strings.Split(box(setup.Preview(m.modeName(), m.port, m.url, m.workspace, lang), contentWidth), "\n")...)
	if m.errText != "" {
		errStart := len(body)
		body = append(body, styleLines(wrapPlain(m.errText, contentWidth), "\033[31m", "\033[0m")...)
		secStart[5] = errStart
		secEnd[5] = len(body)
	} else {
		secStart[5] = previewStart
		secEnd[5] = len(body)
	}

	backLabel := i18n.TLang(lang, "form.cancel", nil)
	if m.back {
		backLabel = i18n.TLang(lang, "form.back", nil)
	}
	labels := []string{
		i18n.TLang(lang, "form.save_start", nil),
		i18n.TLang(lang, "form.save", nil),
		backLabel,
	}
	focusedBtn := -1
	if m.focus == 5 {
		focusedBtn = m.button
	}
	footer := buttonLines(labels, focusedBtn, 0, contentWidth)

	focusIdx := m.focus
	if focusIdx < 0 || focusIdx >= len(secStart) {
		focusIdx = 0
	}
	return composeScreen(m.width, m.height, header, body, footer, &m.scrollTop, secStart[focusIdx], secEnd[focusIdx], m.scrollManual)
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
	m.scrollManual = false
}

func (m *Model) nudge(delta int) {
	m.scrollManual = false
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
	m.scrollManual = false
}

func (m *Model) setCursorEdge(toStart bool) {
	slot := m.fieldIndex()
	if slot < 0 {
		return
	}
	if toStart {
		m.cursors[slot] = 0
	} else {
		text, _ := m.fieldText()
		m.cursors[slot] = len([]rune(text))
	}
	m.scrollManual = false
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
	switch key {
	case "backspace":
		if cur == 0 {
			return
		}
		rs = append(rs[:cur-1], rs[cur:]...)
		cur--
	case "delete":
		if cur >= len(rs) {
			return
		}
		rs = append(rs[:cur], rs[cur+1:]...)
	default:
		rs = append(rs[:cur], append([]rune(key), rs[cur:]...)...)
		cur += utf8.RuneCountInString(key)
	}
	m.setField(string(rs), slot)
	m.cursors[slot] = cur
	m.errText = ""
	m.scrollManual = false
}

func (m *Model) top() int {
	if len(m.screens) == 0 {
		return scrForm
	}
	return m.screens[len(m.screens)-1]
}

func dim(text string) string { return "\033[2m" + text + "\033[0m" }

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

func readOneByte(file *os.File) (byte, error) {
	var one [1]byte
	for {
		n, err := file.Read(one[:])
		if err != nil {
			if errors.Is(err, syscall.EINTR) {
				continue
			}
			return 0, err
		}
		if n == 1 {
			return one[0], nil
		}
	}
}

func readKey(file *os.File) (string, error) {
	b, err := readOneByte(file)
	if err != nil {
		return "", err
	}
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
		var first [1]byte
		n, _ := io.ReadFull(file, first[:1])
		seq := make([]byte, 0, 16)
		if n == 1 {
			seq = append(seq, first[0])
			switch first[0] {
			case '[':
				for len(seq) < 16 {
					var nxt [1]byte
					if _, rErr := file.Read(nxt[:]); rErr != nil {
						break
					}
					seq = append(seq, nxt[0])
					if nxt[0] >= 0x40 && nxt[0] <= 0x7E {
						break
					}
				}
			case 'O':
				var nxt [1]byte
				if _, rErr := file.Read(nxt[:]); rErr == nil {
					seq = append(seq, nxt[0])
				}
			}
		}
		_ = file.SetReadDeadline(time.Time{})
		if n == 0 {
			return "esc", nil
		}
		s := string(seq)
		switch s {
		case "[3~":
			return "delete", nil
		case "[5~":
			return "pgup", nil
		case "[6~":
			return "pgdown", nil
		case "[1~", "[7~", "[H", "OH":
			return "home", nil
		case "[4~", "[8~", "[F", "OF":
			return "end", nil
		}
		switch {
		case strings.HasSuffix(s, "A"):
			return "up", nil
		case strings.HasSuffix(s, "B"):
			return "down", nil
		case strings.HasSuffix(s, "C"):
			return "right", nil
		case strings.HasSuffix(s, "D"):
			return "left", nil
		case strings.HasSuffix(s, "Z"):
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
			next, rErr := readOneByte(file)
			if rErr != nil {
				return "", rErr
			}
			buf = append(buf, next)
		}
		return string(buf), nil
	}
}
