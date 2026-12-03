package tui

import (
	"fmt"
	"strings"
	"unicode"
)

// runeWidth returns the terminal cell width (0, 1, or 2) for r.
func runeWidth(r rune) int {
	if r < 0x20 || (r >= 0x7f && r <= 0x9f) {
		return 0
	}
	if unicode.Is(unicode.Mn, r) || unicode.Is(unicode.Me, r) || unicode.Is(unicode.Cf, r) ||
		(r >= 0x200B && r <= 0x200D) ||
		(r >= 0xFE00 && r <= 0xFE0F) ||
		(r >= 0xE0100 && r <= 0xE01EF) {
		return 0
	}
	if isWideRune(r) {
		return 2
	}
	return 1
}

func isWideRune(r rune) bool {
	return (r >= 0x1100 && r <= 0x115F) ||
		(r >= 0x2329 && r <= 0x232A) ||
		(r >= 0x2E80 && r <= 0x303E) ||
		(r >= 0x3040 && r <= 0xA4CF) ||
		(r >= 0xAC00 && r <= 0xD7A3) ||
		(r >= 0xF900 && r <= 0xFAFF) ||
		(r >= 0xFE10 && r <= 0xFE19) ||
		(r >= 0xFE30 && r <= 0xFE6F) ||
		(r >= 0xFF01 && r <= 0xFF60) ||
		(r >= 0xFFE0 && r <= 0xFFE6) ||
		(r >= 0x1F300 && r <= 0x1FAFF) ||
		(r >= 0x20000 && r <= 0x3FFFD)
}

// visibleWidth returns the rendered column width of s, skipping ANSI CSI/ESC sequences.
func visibleWidth(s string) int {
	width := 0
	for i := 0; i < len(s); {
		if s[i] == '\033' {
			i++
			if i >= len(s) {
				break
			}
			if s[i] == '[' {
				i++
				for i < len(s) && !(s[i] >= 0x40 && s[i] <= 0x7E) {
					i++
				}
				if i < len(s) {
					i++
				}
				continue
			}
			i++
			continue
		}
		r, size := decodeRuneAt(s, i)
		width += runeWidth(r)
		i += size
	}
	return width
}

func decodeRuneAt(s string, i int) (rune, int) {
	b := s[i]
	if b < 0x80 {
		return rune(b), 1
	}
	for _, r := range s[i:] {
		return r, len(string(r))
	}
	return 0, 1
}

// truncateWidth safely truncates plain text to fit within maxCols display columns.
func truncateWidth(s string, maxCols int) string {
	if maxCols <= 0 || s == "" {
		return ""
	}
	var b strings.Builder
	cols := 0
	for _, r := range s {
		w := runeWidth(r)
		if cols+w > maxCols {
			break
		}
		b.WriteRune(r)
		cols += w
	}
	return b.String()
}

// wrapPlain wraps plain text onto lines each <= maxCols display cells wide,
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
		rs := []rune(line)
		start := 0
		for start < len(rs) {
			cols := 0
			lastSpace := -1
			end := start
			for end < len(rs) {
				w := runeWidth(rs[end])
				if cols+w > maxCols {
					break
				}
				cols += w
				if rs[end] == ' ' {
					lastSpace = end
				}
				end++
			}
			if end == start {
				// Single rune wider than remaining limit (safety progress).
				end = start + 1
			}
			if end < len(rs) && lastSpace > start {
				leftW := visibleRunesWidth(rs[start:lastSpace])
				nextTokenW := tokenWidthUntilSpace(rs, lastSpace+1)
				if nextTokenW <= maxCols || leftW >= maxCols/2 {
					out = append(out, string(rs[start:lastSpace]))
					start = lastSpace + 1
					continue
				}
			}
			out = append(out, string(rs[start:end]))
			start = end
		}
	}
	return out
}

func tokenWidthUntilSpace(rs []rune, start int) int {
	w := 0
	for i := start; i < len(rs) && rs[i] != ' '; i++ {
		w += runeWidth(rs[i])
	}
	return w
}

func styleLines(lines []string, prefix, suffix string) []string {
	if prefix == "" && suffix == "" {
		return lines
	}
	out := make([]string, len(lines))
	for i, line := range lines {
		if line == "" {
			out[i] = ""
			continue
		}
		out[i] = prefix + line + suffix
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

func field(value, placeholder string, cur int, focused bool, outerWidth int) string {
	if outerWidth < 8 {
		outerWidth = 8
	}
	innerWidth := outerWidth - 4

	var inner string
	if value == "" {
		if focused {
			vis := truncateWidth(placeholder, innerWidth-1)
			padN := innerWidth - 1 - visibleWidth(vis)
			if padN < 0 {
				padN = 0
			}
			if vis != "" {
				inner = "\033[7m \033[0m" + dim(vis) + strings.Repeat(" ", padN)
			} else {
				inner = "\033[7m \033[0m" + strings.Repeat(" ", padN)
			}
		} else {
			vis := truncateWidth(placeholder, innerWidth)
			padN := innerWidth - visibleWidth(vis)
			if padN < 0 {
				padN = 0
			}
			if vis != "" {
				inner = dim(vis) + strings.Repeat(" ", padN)
			} else {
				inner = strings.Repeat(" ", padN)
			}
		}
	} else {
		rs := []rune(value)
		if cur < 0 {
			cur = 0
		}
		if cur > len(rs) {
			cur = len(rs)
		}
		if !focused {
			vis := truncateWidth(value, innerWidth)
			padN := innerWidth - visibleWidth(vis)
			if padN < 0 {
				padN = 0
			}
			inner = vis + strings.Repeat(" ", padN)
		} else {
			inner = renderFocusedFieldInner(rs, cur, innerWidth)
		}
	}

	bar := strings.Repeat("─", outerWidth-2)
	borderStart, borderEnd := "", ""
	if focused {
		borderStart = "\033[36m"
		borderEnd = "\033[0m"
	}
	top := borderStart + "╭" + bar + "╮" + borderEnd
	mid := borderStart + "│" + borderEnd + " " + inner + " " + borderStart + "│" + borderEnd
	bot := borderStart + "╰" + bar + "╯" + borderEnd
	return top + "\n" + mid + "\n" + bot
}

func renderFocusedFieldInner(rs []rune, cur, innerWidth int) string {
	curW := 1
	if cur < len(rs) {
		if w := runeWidth(rs[cur]); w > 0 {
			curW = w
		}
	}

	// Find how much context after the cursor we'd like to keep visible when overflowing.
	rightReserve := innerWidth / 4
	if rightReserve > 4 {
		rightReserve = 4
	}
	rightAvail := 0
	for i := cur + 1; i < len(rs) && rightAvail < rightReserve; i++ {
		rightAvail += runeWidth(rs[i])
	}
	maxLeftCols := innerWidth - curW - rightAvail
	if maxLeftCols < 0 {
		maxLeftCols = innerWidth - curW
	}
	if maxLeftCols < 0 {
		maxLeftCols = 0
	}

	// If whole text + trailing space fits from 0, avoid horizontal scroll.
	totalW := visibleRunesWidth(rs)
	trailingIfAtEnd := 0
	if cur == len(rs) {
		trailingIfAtEnd = 1
	}
	start := 0
	if totalW+trailingIfAtEnd > innerWidth {
		start = cur
		usedLeft := 0
		for start > 0 {
			w := runeWidth(rs[start-1])
			if usedLeft+w > maxLeftCols {
				break
			}
			usedLeft += w
			start--
		}
	}

	end := start
	usedCols := 0
	for end < len(rs) {
		w := runeWidth(rs[end])
		// Always include rs[cur] if end == cur, and ensure trail cursor fits when cur==len(rs).
		if usedCols+w > innerWidth {
			break
		}
		usedCols += w
		end++
	}
	if end < cur {
		end = cur
	}
	if cur == len(rs) && end == len(rs) && usedCols+1 > innerWidth && start < end {
		// Trim one rune from the left so the trailing cursor stays visible.
		for start < end && usedCols+1 > innerWidth {
			usedCols -= runeWidth(rs[start])
			start++
		}
	}

	var b strings.Builder
	actualCols := 0
	for i := start; i < end; i++ {
		w := runeWidth(rs[i])
		if i == cur {
			b.WriteString("\033[7m")
			b.WriteRune(rs[i])
			b.WriteString("\033[0m")
		} else {
			b.WriteRune(rs[i])
		}
		actualCols += w
	}
	if cur == len(rs) && actualCols < innerWidth {
		b.WriteString("\033[7m \033[0m")
		actualCols++
	}
	padN := innerWidth - actualCols
	if padN > 0 {
		b.WriteString(strings.Repeat(" ", padN))
	}
	return b.String()
}

func visibleRunesWidth(rs []rune) int {
	w := 0
	for _, r := range rs {
		w += runeWidth(r)
	}
	return w
}

func box(text string, outerWidth int) string {
	if outerWidth < 8 {
		outerWidth = 8
	}
	innerWidth := outerWidth - 4
	lines := wrapPlain(text, innerWidth)
	bar := strings.Repeat("─", outerWidth-2)
	var b strings.Builder
	b.WriteString("\033[36m┌" + bar + "┐\033[0m\n")
	for _, line := range lines {
		w := visibleWidth(line)
		padN := innerWidth - w
		if padN < 0 {
			padN = 0
		}
		b.WriteString("\033[36m│\033[0m " + line + strings.Repeat(" ", padN) + " \033[36m│\033[0m\n")
	}
	b.WriteString("\033[36m└" + bar + "┘\033[0m")
	return b.String()
}

func radioLines(label string, on, focused bool, contentWidth int) []string {
	mark := "○"
	if on {
		mark = "◉"
	}
	prefix := "  "
	if focused {
		prefix = "> "
	}
	firstPrefix := prefix + mark + " "
	wrapWidth := contentWidth - 4
	if wrapWidth < 8 {
		wrapWidth = 8
	}
	wrapped := wrapPlain(label, wrapWidth)
	if len(wrapped) == 0 {
		return []string{firstPrefix}
	}
	out := make([]string, len(wrapped))
	for i, part := range wrapped {
		if i == 0 {
			out[i] = firstPrefix + part
		} else {
			out[i] = "    " + part
		}
	}
	return out
}

func buttonLines(labels []string, focusedIdx, primaryIdx, contentWidth int) []string {
	if len(labels) == 0 {
		return nil
	}
	var rows []string
	var cur strings.Builder
	curW := 0
	for i, label := range labels {
		btn := button(label, i == focusedIdx, i == primaryIdx)
		w := visibleWidth(btn)
		if curW > 0 && curW+2+w > contentWidth {
			rows = append(rows, cur.String())
			cur.Reset()
			curW = 0
		}
		if curW > 0 {
			cur.WriteString("  ")
			curW += 2
		}
		cur.WriteString(btn)
		curW += w
	}
	if cur.Len() > 0 {
		rows = append(rows, cur.String())
	}
	return rows
}

func composeScreen(width, height int, header, body, footer []string, scrollTop *int, focusStart, focusEnd int, scrollManual bool) string {
	effWidth := width
	if effWidth <= 0 {
		effWidth = 80
	}
	marginX, contentWidth := layoutMetrics(effWidth)

	var lines []string
	if height <= 0 {
		// Headless/unsized rendering preserves full content without viewport clipping.
		lines = append(lines, "")
		lines = append(lines, header...)
		lines = append(lines, "")
		lines = append(lines, body...)
		lines = append(lines, "")
		lines = append(lines, footer...)
		return indentLines(lines, marginX, width)
	}

	topPad := 0
	if height >= 12 {
		topPad = 1
	}

	// Reserve space for header, footer, and 1 separator line when possible.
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
		lines = append(lines, body[top:end]...)

		if sepLines > 0 {
			if len(body) > bodyHeight {
				lines = append(lines, scrollIndicatorLine(top, end, len(body), contentWidth))
			} else {
				lines = append(lines, "")
			}
		}
	} else if sepLines > 0 {
		lines = append(lines, "")
	}

	lines = append(lines, footer...)
	if len(lines) > height {
		lines = lines[:height]
	}
	return indentLines(lines, marginX, width)
}

func scrollIndicatorLine(top, end, total, contentWidth int) string {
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
		return dim(truncateWidth(label, contentWidth))
	}
	left := (contentWidth - lw) / 2
	right := contentWidth - lw - left
	return dim(strings.Repeat("─", left) + label + strings.Repeat("─", right))
}

func indentLines(lines []string, marginX, maxWidth int) string {
	padPrefix := ""
	if marginX > 0 {
		padPrefix = strings.Repeat(" ", marginX)
	}
	out := make([]string, len(lines))
	for i, line := range lines {
		if line == "" {
			out[i] = ""
			continue
		}
		l := padPrefix + line
		if maxWidth > 0 && visibleWidth(l) > maxWidth && !strings.Contains(l, "\033[") {
			l = truncateWidth(l, maxWidth)
		}
		out[i] = l
	}
	return strings.Join(out, "\n")
}

// formatRawFrame turns a view string into raw-mode ANSI output:
// home cursor, CRLF line endings with per-line clear-to-EOL, and clear-below.
// No trailing CRLF is emitted after the final line so an exact-height view
// never scrolls the top row off screen.
func formatRawFrame(view string) string {
	lines := strings.Split(view, "\n")
	var b strings.Builder
	b.Grow(len(view) + len(lines)*6 + 16)
	b.WriteString("\033[H")
	for i, line := range lines {
		if i > 0 {
			b.WriteString("\r\n")
		}
		b.WriteString(line)
		b.WriteString("\033[K")
	}
	b.WriteString("\033[J")
	return b.String()
}
