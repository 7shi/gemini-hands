package tui

import (
	"fmt"
	"strings"

	"github.com/charmbracelet/bubbles/cursor"
	"github.com/charmbracelet/bubbles/textinput"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
)

// ANSI-256 colors chosen for clear contrast on both dark and light terminals
// without emitting OSC 11 background queries.
var (
	colorAccent      = lipgloss.Color("39")
	colorSelected    = lipgloss.Color("34")
	colorBorderMuted = lipgloss.Color("240")
	colorMuted       = lipgloss.Color("245")
	colorText        = lipgloss.Color("252")
	colorHighlightBg = lipgloss.Color("24")
	colorHighlightFg = lipgloss.Color("255")
	colorPrimaryBg   = lipgloss.Color("25")
	colorSecondaryBg = lipgloss.Color("238")
	colorFocusFg     = lipgloss.Color("16")
	colorError       = lipgloss.Color("203")
	colorTrack       = lipgloss.Color("238")
)

type hitZone int

const (
	zoneLang hitZone = iota
	zoneMode
	zoneField
	zoneButton
)

type bodyHit struct {
	zone  hitZone
	index int
	y0    int
	y1    int
}

type buttonHit struct {
	index int
	row   int
	x0    int
	x1    int
}

type hitBox struct {
	zone  hitZone
	index int
	x0    int
	x1    int
	y0    int
	y1    int
}

type buttonSpec struct {
	label   string
	focused bool
	primary bool
}

func (h hitBox) contains(x, y int) bool {
	return x >= h.x0 && x < h.x1 && y >= h.y0 && y < h.y1
}

func ensureRenderer(r *lipgloss.Renderer) *lipgloss.Renderer {
	if r != nil {
		return r
	}
	return lipgloss.DefaultRenderer()
}

// visibleWidth returns the rendered display-column width of s, ignoring ANSI sequences.
func visibleWidth(s string) int {
	return ansi.StringWidth(s)
}

// truncateWidth safely truncates s to fit within maxCols display columns.
func truncateWidth(s string, maxCols int) string {
	if maxCols <= 0 || s == "" {
		return ""
	}
	return ansi.Truncate(s, maxCols, "")
}

func clampWidth(s string, maxCols int) string {
	if maxCols <= 0 || s == "" {
		return ""
	}
	if visibleWidth(s) <= maxCols {
		return s
	}
	cut := ansi.Truncate(s, maxCols, "")
	if strings.Contains(s, "\033[") && !strings.HasSuffix(cut, "\033[0m") {
		cut += "\033[0m"
	}
	return cut
}

func padRightCells(s string, targetCols int) string {
	if targetCols <= 0 {
		return ""
	}
	s = clampWidth(s, targetCols)
	w := visibleWidth(s)
	if w < targetCols {
		s += strings.Repeat(" ", targetCols-w)
	}
	return s
}

// wrapPlain wraps text onto lines each <= maxCols display cells wide,
// preserving explicit newlines and blank lines.
func wrapPlain(text string, maxCols int) []string {
	if maxCols < 2 {
		maxCols = 2
	}
	rawLines := strings.Split(text, "\n")
	out := make([]string, 0, len(rawLines))
	for _, line := range rawLines {
		if line == "" {
			out = append(out, "")
			continue
		}
		wrapped := ansi.Wrap(line, maxCols, " ")
		for _, part := range strings.Split(wrapped, "\n") {
			for visibleWidth(part) > maxCols {
				chunk := ansi.Truncate(part, maxCols, "")
				if chunk == "" {
					break
				}
				out = append(out, chunk)
				part = strings.TrimPrefix(part, chunk)
			}
			out = append(out, part)
		}
	}
	return out
}

func styleLines(lines []string, style lipgloss.Style) []string {
	out := make([]string, len(lines))
	for i, line := range lines {
		if line == "" {
			out[i] = ""
			continue
		}
		out[i] = style.Render(line)
	}
	return out
}

func layoutMetrics(width int) (marginX, contentWidth int) {
	if width <= 0 {
		width = 80
	}
	switch {
	case width >= 36:
		marginX = 2
	case width >= 20:
		marginX = 1
	default:
		marginX = 0
	}
	contentWidth = width - 2*marginX
	if width >= 12 && contentWidth < 12 {
		contentWidth = 12
		marginX = (width - contentWidth) / 2
		if marginX < 0 {
			marginX = 0
		}
	}
	if contentWidth > width {
		contentWidth = width
	}
	if contentWidth < 8 {
		contentWidth = 8
	}
	return marginX, contentWidth
}

func newConfiguredInput(r *lipgloss.Renderer, limit int) textinput.Model {
	r = ensureRenderer(r)
	ti := textinput.New()
	ti.Prompt = ""
	ti.CharLimit = limit
	ti.PlaceholderStyle = r.NewStyle().Foreground(colorMuted)
	ti.TextStyle = r.NewStyle()
	_ = ti.Cursor.SetMode(cursor.CursorStatic)
	return ti
}

func field(value, placeholder string, cur int, focused bool, outerWidth int) string {
	ti := newConfiguredInput(nil, 0)
	ti.Placeholder = placeholder
	ti.SetValue(value)
	ti.SetCursor(cur)
	if focused {
		ti.Focus()
	} else {
		ti.Blur()
	}
	return renderInputBox(nil, ti, focused, outerWidth)
}

func renderInputBox(r *lipgloss.Renderer, ti textinput.Model, focused bool, outerWidth int) string {
	r = ensureRenderer(r)
	if outerWidth < 8 {
		outerWidth = 8
	}
	innerWidth := outerWidth - 4

	viewModel := ti
	tiWidth := innerWidth - 1
	if tiWidth < 4 {
		tiWidth = 4
	}
	viewModel.Width = tiWidth
	viewModel.PlaceholderStyle = r.NewStyle().Foreground(colorMuted)
	viewModel.TextStyle = r.NewStyle()
	viewModel.Cursor.TextStyle = r.NewStyle()
	viewModel.SetCursor(viewModel.Position())

	inner := padRightCells(viewModel.View(), innerWidth)

	borderColor := colorBorderMuted
	if focused {
		borderColor = colorAccent
	}
	cardStyle := r.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(borderColor).
		Padding(0, 1)
	return cardStyle.Render(inner)
}

func box(text string, outerWidth int) string {
	return renderCard(nil, text, outerWidth, colorAccent, false)
}

func renderCard(r *lipgloss.Renderer, text string, outerWidth int, borderColor lipgloss.Color, verticalPad bool) string {
	r = ensureRenderer(r)
	if outerWidth < 8 {
		outerWidth = 8
	}
	innerWidth := outerWidth - 4
	lines := wrapPlain(text, innerWidth)
	padded := make([]string, len(lines))
	for i, line := range lines {
		padded[i] = padRightCells(line, innerWidth)
	}
	padV := 0
	if verticalPad {
		padV = 1
	}
	cardStyle := r.NewStyle().
		Border(lipgloss.NormalBorder()).
		BorderForeground(borderColor).
		Padding(padV, 1)
	return cardStyle.Render(strings.Join(padded, "\n"))
}

func renderRadioGroup(r *lipgloss.Renderer, labels []string, selected int, focusedGroup bool, outerWidth int, zone hitZone) ([]string, []bodyHit) {
	r = ensureRenderer(r)
	if outerWidth < 12 {
		outerWidth = 12
	}
	innerWidth := outerWidth - 2
	wrapWidth := innerWidth - 4
	if wrapWidth < 6 {
		wrapWidth = 6
	}

	activeStyle := r.NewStyle().Background(colorHighlightBg).Foreground(colorHighlightFg).Bold(true)
	selectedDotStyle := r.NewStyle().Foreground(colorSelected)
	selectedTextStyle := r.NewStyle().Bold(true)
	mutedDotStyle := r.NewStyle().Foreground(colorMuted)

	var innerRows []string
	hits := make([]bodyHit, 0, len(labels))

	for i, label := range labels {
		on := i == selected
		active := focusedGroup && on
		wrapped := wrapPlain(label, wrapWidth)
		if len(wrapped) == 0 {
			wrapped = []string{""}
		}

		startRow := len(innerRows)
		for rowIdx, part := range wrapped {
			var plainPrefix string
			switch {
			case rowIdx > 0:
				plainPrefix = "    "
			case active:
				plainPrefix = "▸ ● "
			case on:
				plainPrefix = "  ● "
			default:
				plainPrefix = "  ○ "
			}

			switch {
			case active:
				raw := padRightCells(plainPrefix+part, innerWidth)
				innerRows = append(innerRows, activeStyle.Render(raw))
			case on:
				padN := innerWidth - visibleWidth(plainPrefix+part)
				if padN < 0 {
					padN = 0
				}
				var rowText string
				if rowIdx == 0 {
					rowText = "  " + selectedDotStyle.Render("●") + " " + selectedTextStyle.Render(part) + strings.Repeat(" ", padN)
				} else {
					rowText = "    " + selectedTextStyle.Render(part) + strings.Repeat(" ", padN)
				}
				innerRows = append(innerRows, rowText)
			default:
				padN := innerWidth - visibleWidth(plainPrefix+part)
				if padN < 0 {
					padN = 0
				}
				var rowText string
				if rowIdx == 0 {
					rowText = "  " + mutedDotStyle.Render("○") + " " + part + strings.Repeat(" ", padN)
				} else {
					rowText = "    " + part + strings.Repeat(" ", padN)
				}
				innerRows = append(innerRows, rowText)
			}
		}
		// Offset by +1 to account for the rounded box's top border line.
		hits = append(hits, bodyHit{
			zone:  zone,
			index: i,
			y0:    startRow + 1,
			y1:    len(innerRows) + 1,
		})
	}

	borderColor := colorBorderMuted
	if focusedGroup {
		borderColor = colorAccent
	}
	framed := r.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(borderColor).
		Render(strings.Join(innerRows, "\n"))
	return strings.Split(framed, "\n"), hits
}

func renderButtons(r *lipgloss.Renderer, specs []buttonSpec, contentWidth int) ([]string, []buttonHit) {
	r = ensureRenderer(r)
	if len(specs) == 0 {
		return nil, nil
	}

	focusBtnStyle := r.NewStyle().Background(colorAccent).Foreground(colorFocusFg).Bold(true).Padding(0, 2)
	primaryBtnStyle := r.NewStyle().Background(colorPrimaryBg).Foreground(colorHighlightFg).Bold(true).Padding(0, 2)
	secondaryBtnStyle := r.NewStyle().Background(colorSecondaryBg).Foreground(colorText).Padding(0, 2)

	var rows []string
	var hits []buttonHit
	var cur strings.Builder
	curW := 0

	for i, spec := range specs {
		var rendered string
		switch {
		case spec.focused:
			rendered = focusBtnStyle.Render("▸ " + spec.label)
		case spec.primary:
			rendered = primaryBtnStyle.Render(spec.label)
		default:
			rendered = secondaryBtnStyle.Render(spec.label)
		}
		if contentWidth > 0 && visibleWidth(rendered) > contentWidth {
			rendered = clampWidth(rendered, contentWidth)
		}
		w := visibleWidth(rendered)
		if curW > 0 && contentWidth > 0 && curW+2+w > contentWidth {
			rows = append(rows, cur.String())
			cur.Reset()
			curW = 0
		}
		if curW > 0 {
			cur.WriteString("  ")
			curW += 2
		}
		hits = append(hits, buttonHit{
			index: i,
			row:   len(rows),
			x0:    curW,
			x1:    curW + w,
		})
		cur.WriteString(rendered)
		curW += w
	}
	if cur.Len() > 0 {
		rows = append(rows, cur.String())
	}
	return rows, hits
}

func renderScrollbarColumn(r *lipgloss.Renderer, top, bodyHeight, total int) []string {
	if bodyHeight <= 0 || total <= bodyHeight {
		return nil
	}
	r = ensureRenderer(r)
	thumbSize := bodyHeight * bodyHeight / total
	if thumbSize < 1 {
		thumbSize = 1
	}
	if thumbSize >= bodyHeight && bodyHeight > 1 {
		thumbSize = bodyHeight - 1
	}
	maxTop := total - bodyHeight
	thumbStart := 0
	if maxTop > 0 {
		thumbStart = (top*(bodyHeight-thumbSize) + maxTop/2) / maxTop
	}
	if thumbStart+thumbSize > bodyHeight {
		thumbStart = bodyHeight - thumbSize
	}

	trackChar := r.NewStyle().Foreground(colorTrack).Render("│")
	thumbChar := r.NewStyle().Foreground(colorAccent).Render("┃")

	col := make([]string, bodyHeight)
	for i := 0; i < bodyHeight; i++ {
		if i >= thumbStart && i < thumbStart+thumbSize {
			col[i] = thumbChar
		} else {
			col[i] = trackChar
		}
	}
	return col
}

func scrollIndicatorLine(r *lipgloss.Renderer, top, end, total, contentWidth int) string {
	r = ensureRenderer(r)
	muted := r.NewStyle().Foreground(colorMuted)
	up := " "
	if top > 0 {
		up = "▲"
	}
	down := " "
	if end < total {
		down = "▼"
	}
	label := fmt.Sprintf(" %s %d-%d/%d %s ", up, top+1, end, total, down)
	lw := visibleWidth(label)
	if lw >= contentWidth {
		return muted.Render(truncateWidth(label, contentWidth))
	}
	left := (contentWidth - lw) / 2
	right := contentWidth - lw - left
	return muted.Render(strings.Repeat("─", left) + label + strings.Repeat("─", right))
}

func composeScreenWithHits(
	r *lipgloss.Renderer,
	width, height int,
	header, body, footer []string,
	scrollTop *int,
	focusStart, focusEnd int,
	scrollManual bool,
	bodyHits []bodyHit,
	footerHits []buttonHit,
) (string, []hitBox) {
	effWidth := width
	if effWidth <= 0 {
		effWidth = 80
	}
	marginX, contentWidth := layoutMetrics(effWidth)

	var lines []string
	var visibleTop, visibleEnd int
	var bodyScreenStart, footerScreenStart int
	var scrollbar []string

	if height <= 0 {
		lines = append(lines, "")
		lines = append(lines, header...)
		lines = append(lines, "")
		bodyScreenStart = len(lines)
		lines = append(lines, body...)
		visibleTop = 0
		visibleEnd = len(body)
		lines = append(lines, "")
		footerScreenStart = len(lines)
		lines = append(lines, footer...)
	} else {
		topPad := 0
		if height >= 12 {
			topPad = 1
		}
		sepLines := 1
		fixed := topPad + len(header) + len(footer) + sepLines
		if fixed >= height {
			topPad = 0
			fixed = len(header) + len(footer) + sepLines
			if fixed >= height {
				sepLines = 0
				fixed = len(header) + len(footer)
			}
		}
		bodyHeight := height - fixed
		if bodyHeight < 0 {
			bodyHeight = 0
		}

		if topPad > 0 {
			lines = append(lines, "")
		}
		lines = append(lines, header...)
		bodyScreenStart = len(lines)

		if bodyHeight > 0 && len(body) > 0 {
			top := 0
			if scrollTop != nil {
				top = *scrollTop
			}
			maxTop := len(body) - bodyHeight
			if maxTop < 0 {
				maxTop = 0
			}
			if len(body) <= bodyHeight {
				top = 0
			} else if !scrollManual && focusStart >= 0 && focusEnd > focusStart {
				if focusEnd-focusStart > bodyHeight {
					if focusStart < top || focusStart >= top+bodyHeight {
						top = focusStart
					}
				} else {
					if focusStart < top {
						top = focusStart
					} else if focusEnd > top+bodyHeight {
						top = focusEnd - bodyHeight
					}
				}
			}
			if top > maxTop {
				top = maxTop
			}
			if top < 0 {
				top = 0
			}
			if scrollTop != nil {
				*scrollTop = top
			}
			end := top + bodyHeight
			if end > len(body) {
				end = len(body)
			}
			visibleTop = top
			visibleEnd = end
			lines = append(lines, body[top:end]...)

			if marginX > 0 && len(body) > bodyHeight {
				scrollbar = renderScrollbarColumn(r, top, end-top, len(body))
			}

			if sepLines > 0 {
				if len(body) > bodyHeight {
					lines = append(lines, scrollIndicatorLine(r, top, end, len(body), contentWidth))
				} else {
					lines = append(lines, "")
				}
			}
		} else if sepLines > 0 {
			lines = append(lines, "")
		}

		footerScreenStart = len(lines)
		lines = append(lines, footer...)
		if len(lines) > height {
			lines = lines[:height]
		}
	}

	screenHits := make([]hitBox, 0, len(bodyHits)+len(footerHits))
	for _, bh := range bodyHits {
		y0 := max(bh.y0, visibleTop)
		y1 := min(bh.y1, visibleEnd)
		if y1 <= y0 {
			continue
		}
		sy0 := bodyScreenStart + (y0 - visibleTop)
		sy1 := bodyScreenStart + (y1 - visibleTop)
		screenHits = append(screenHits, hitBox{
			zone:  bh.zone,
			index: bh.index,
			x0:    marginX,
			x1:    marginX + contentWidth,
			y0:    sy0,
			y1:    sy1,
		})
	}
	for _, fh := range footerHits {
		sy := footerScreenStart + fh.row
		if height > 0 && sy >= len(lines) {
			continue
		}
		screenHits = append(screenHits, hitBox{
			zone:  zoneButton,
			index: fh.index,
			x0:    marginX + fh.x0,
			x1:    marginX + fh.x1,
			y0:    sy,
			y1:    sy + 1,
		})
	}

	padPrefix := ""
	if marginX > 0 {
		padPrefix = strings.Repeat(" ", marginX)
	}
	out := make([]string, len(lines))
	for i, line := range lines {
		barIdx := i - bodyScreenStart
		hasBar := scrollbar != nil && barIdx >= 0 && barIdx < len(scrollbar)
		if line == "" && !hasBar {
			out[i] = ""
			continue
		}
		var formatted string
		if hasBar {
			padded := padRightCells(line, contentWidth)
			if marginX >= 2 {
				formatted = padPrefix + padded + " " + scrollbar[barIdx]
			} else {
				formatted = padPrefix + padded + scrollbar[barIdx]
			}
		} else {
			formatted = padPrefix + line
		}
		if width > 0 {
			formatted = clampWidth(formatted, width)
		}
		out[i] = formatted
	}
	return strings.Join(out, "\n"), screenHits
}
