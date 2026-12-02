package guard

import (
	"strconv"
	"strings"
	"unicode/utf8"
)

type parseError struct{ msg string }

func (e *parseError) Error() string { return e.msg }

func parseErr(msg string) error { return &parseError{msg: msg} }

func parseReason(err error) string {
	return "command syntax could not be parsed safely (" + err.Error() + ")"
}

var ansiSimple = map[byte]string{
	'a':  "\a",
	'b':  "\b",
	'e':  "\x1b",
	'E':  "\x1b",
	'f':  "\f",
	'n':  "\n",
	'r':  "\r",
	't':  "\t",
	'v':  "\v",
	'\\': "\\",
	'\'': "'",
	'"':  "\"",
	'?':  "?",
}

// expandANSI decodes bash/zsh $'...' quotes outside other quotes into
// single-quoted text, matching guard.py.
func expandANSI(command string) (string, error) {
	var out strings.Builder
	i := 0
	n := len(command)
	inSingle := false
	inDouble := false
	for i < n {
		ch := command[i]
		if inSingle {
			out.WriteByte(ch)
			if ch == '\'' {
				inSingle = false
			}
			i++
			continue
		}
		if inDouble {
			if ch == '\\' && i+1 < n {
				out.WriteString(command[i : i+2])
				i += 2
				continue
			}
			out.WriteByte(ch)
			if ch == '"' {
				inDouble = false
			}
			i++
			continue
		}
		if ch == '\\' && i+1 < n {
			out.WriteString(command[i : i+2])
			i += 2
			continue
		}
		if ch == '\'' {
			inSingle = true
			out.WriteByte(ch)
			i++
			continue
		}
		if ch == '"' {
			inDouble = true
			out.WriteByte(ch)
			i++
			continue
		}
		if ch == '$' && i+1 < n && command[i+1] == '\'' {
			decoded, end, err := decodeANSI(command, i+2, true)
			if err != nil {
				return "", err
			}
			out.WriteString(shellQuote(decoded))
			i = end
			continue
		}
		out.WriteByte(ch)
		i++
	}
	if inSingle || inDouble {
		return "", parseErr("unclosed quote")
	}
	return out.String(), nil
}

func decodeCEscapes(text string) string {
	decoded, _, _ := decodeANSI(text, 0, false)
	return decoded
}

func decodeANSI(text string, start int, stopQuote bool) (string, int, error) {
	var chars []rune
	i := start
	n := len(text)
	for i < n {
		ch := text[i]
		if stopQuote && ch == '\'' {
			return string(chars), i + 1, nil
		}
		if ch == '\\' {
			i++
			if i >= n {
				if stopQuote {
					return "", 0, parseErr("unterminated ANSI-C escape")
				}
				chars = append(chars, '\\')
				break
			}
			esc := text[i]
			if simple, ok := ansiSimple[esc]; ok {
				chars = append(chars, []rune(simple)...)
				i++
				continue
			}
			if esc == 'x' {
				j := i + 1
				for j < n && j < i+1+2 && isHex(text[j]) {
					j++
				}
				if j == i+1 {
					return "", 0, parseErr("invalid hex escape in ANSI-C quote")
				}
				value, err := strconv.ParseInt(text[i+1:j], 16, 32)
				if err != nil {
					return "", 0, parseErr("invalid hex escape in ANSI-C quote")
				}
				chars = append(chars, rune(value))
				i = j
				continue
			}
			if esc == 'u' || esc == 'U' {
				width := 4
				if esc == 'U' {
					width = 8
				}
				end := i + 1 + width
				if end > n {
					end = n
				}
				hexPart := text[i+1 : end]
				if hexPart == "" || len(hexPart) < 1 || !allHex(hexPart) {
					return "", 0, parseErr("invalid unicode escape in ANSI-C quote")
				}
				// Python accepts a short hex run only when every char is hex,
				// but the width is fixed: it slices exactly `width` chars and
				// requires all of them to be hex. A short tail fails.
				if len(hexPart) != width {
					return "", 0, parseErr("invalid unicode escape in ANSI-C quote")
				}
				value, err := strconv.ParseInt(hexPart, 16, 32)
				if err != nil || value > 0x10FFFF {
					return "", 0, parseErr("unicode escape out of range")
				}
				chars = append(chars, rune(value))
				i += 1 + len(hexPart)
				continue
			}
			if esc >= '0' && esc <= '7' {
				j := i
				for j < n && j < i+3 && text[j] >= '0' && text[j] <= '7' {
					j++
				}
				value, _ := strconv.ParseInt(text[i:j], 8, 32)
				chars = append(chars, rune(value&0xFF))
				i = j
				continue
			}
			if esc == 'c' && i+1 < n {
				chars = append(chars, rune(byte(strings.ToUpper(string(text[i+1]))[0])^0x40))
				i += 2
				continue
			}
			chars = append(chars, '\\', rune(esc))
			i++
			continue
		}
		r, size := utf8.DecodeRuneInString(text[i:])
		chars = append(chars, r)
		i += size
	}
	if stopQuote {
		return "", 0, parseErr("unterminated ANSI-C quote")
	}
	return string(chars), n, nil
}

func isHex(b byte) bool {
	return (b >= '0' && b <= '9') || (b >= 'a' && b <= 'f') || (b >= 'A' && b <= 'F')
}

func allHex(s string) bool {
	for i := 0; i < len(s); i++ {
		if !isHex(s[i]) {
			return false
		}
	}
	return true
}

func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'"'"'`) + "'"
}

func extractSubs(command string) ([]string, error) {
	var found []string
	i := 0
	n := len(command)
	inSingle := false
	inDouble := false
	for i < n {
		ch := command[i]
		if inSingle {
			if ch == '\'' {
				inSingle = false
			}
			i++
			continue
		}
		if ch == '\\' && i+1 < n {
			i += 2
			continue
		}
		if !inDouble && ch == '\'' {
			inSingle = true
			i++
			continue
		}
		if ch == '"' {
			inDouble = !inDouble
			i++
			continue
		}
		if ch == '`' {
			inner, end, err := readBacktick(command, i+1, inDouble)
			if err != nil {
				return nil, err
			}
			found = append(found, inner)
			i = end
			continue
		}
		if ch == '$' && i+1 < n && command[i+1] == '(' {
			inner, end, err := readDollarParen(command, i+2)
			if err != nil {
				return nil, err
			}
			found = append(found, inner)
			i = end
			continue
		}
		i++
	}
	return found, nil
}

func readBacktick(text string, start int, inDouble bool) (string, int, error) {
	var buf strings.Builder
	i := start
	n := len(text)
	for i < n {
		ch := text[i]
		if ch == '\\' && i+1 < n {
			nxt := text[i+1]
			if nxt == '$' || nxt == '`' || nxt == '\\' || (inDouble && nxt == '"') {
				buf.WriteByte(nxt)
			} else {
				buf.WriteByte(ch)
				buf.WriteByte(nxt)
			}
			i += 2
			continue
		}
		if ch == '`' {
			return buf.String(), i + 1, nil
		}
		buf.WriteByte(ch)
		i++
	}
	return "", 0, parseErr("unterminated backtick substitution")
}

func readDollarParen(text string, start int) (string, int, error) {
	i := start
	n := len(text)
	depth := 1
	inSingle := false
	inDouble := false
	for i < n {
		ch := text[i]
		if inSingle {
			if ch == '\'' {
				inSingle = false
			}
			i++
			continue
		}
		if ch == '\\' && i+1 < n {
			i += 2
			continue
		}
		if inDouble {
			if ch == '"' {
				inDouble = false
			}
			i++
			continue
		}
		if ch == '\'' {
			inSingle = true
			i++
			continue
		}
		if ch == '"' {
			inDouble = true
			i++
			continue
		}
		if ch == '(' {
			depth++
		} else if ch == ')' {
			depth--
			if depth == 0 {
				return text[start:i], i + 1, nil
			}
		}
		i++
	}
	return "", 0, parseErr("unterminated $(...) substitution")
}

func isPunct(b byte) bool {
	switch b {
	case ';', '&', '|', '(', ')', '\n':
		return true
	default:
		return false
	}
}

// tokenize splits a command the way Python's shlex does in guard.py:
// posix quotes, whitespace_split, and punctuation runs of ;&|() and newline.
func tokenize(command string) ([]string, error) {
	var tokens []string
	buf := make([]byte, 0, 32)
	flush := func() {
		if len(buf) > 0 {
			tokens = append(tokens, string(buf))
			buf = buf[:0]
		}
	}
	i := 0
	n := len(command)
	for i < n {
		c := command[i]
		switch c {
		case ' ', '\t':
			flush()
			i++
		case '\'':
			i++
			for {
				if i >= n {
					return nil, parseErr("No closing quotation")
				}
				if command[i] == '\'' {
					i++
					break
				}
				buf = append(buf, command[i])
				i++
			}
		case '"':
			i++
			for {
				if i >= n {
					return nil, parseErr("No closing quotation")
				}
				if command[i] == '"' {
					i++
					break
				}
				if command[i] == '\\' && i+1 < n {
					nxt := command[i+1]
					if nxt == '\\' || nxt == '"' {
						buf = append(buf, nxt)
						i += 2
						continue
					}
					buf = append(buf, '\\', nxt)
					i += 2
					continue
				}
				buf = append(buf, command[i])
				i++
			}
		case '\\':
			if i+1 >= n {
				buf = append(buf, '\\')
				i++
				continue
			}
			buf = append(buf, command[i+1])
			i += 2
		default:
			if isPunct(c) {
				flush()
				j := i
				for j < n && isPunct(command[j]) {
					j++
				}
				tokens = append(tokens, command[i:j])
				i = j
				continue
			}
			buf = append(buf, c)
			i++
		}
	}
	flush()
	return tokens, nil
}

func isChainSep(token string) bool {
	if token == "" {
		return false
	}
	for i := 0; i < len(token); i++ {
		switch token[i] {
		case ';', '&', '|', '(', ')', '\n':
		default:
			return false
		}
	}
	return true
}

// pipelines tokenizes command into chains of pipeline stages.
func pipelines(command string) ([][][]string, error) {
	tokens, err := tokenize(strings.ReplaceAll(command, "\r", "\n"))
	if err != nil {
		return nil, err
	}
	groups := [][][]string{{{}}}
	for _, token := range tokens {
		last := len(groups) - 1
		stage := len(groups[last]) - 1
		if token == "|" || token == "|&" {
			if len(groups[last][stage]) > 0 {
				groups[last] = append(groups[last], []string{})
			}
			continue
		}
		if isChainSep(token) {
			if len(groups[last][stage]) > 0 {
				groups = append(groups, [][]string{{}})
			}
			continue
		}
		groups[last][stage] = append(groups[last][stage], token)
	}
	cleaned := make([][][]string, 0, len(groups))
	for _, pipe := range groups {
		var stages [][]string
		for _, stage := range pipe {
			if len(stage) > 0 {
				stages = append(stages, stage)
			}
		}
		if len(stages) > 0 {
			cleaned = append(cleaned, stages)
		}
	}
	return cleaned, nil
}
