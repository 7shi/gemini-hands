// Package codemode runs execute snippets in a subprocess of this binary.
package codemode

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"unicode"
)

// Validate rejects imports, dunder names, and private attributes before execution.
func Validate(code string) error {
	tokens := scan(code)
	for i, tok := range tokens {
		if tok == "import" || (tok == "from" && i+1 < len(tokens)) {
			if tok == "import" || (i+2 < len(tokens) && tokens[i+2] == "import") {
				return fmt.Errorf("imports are not allowed in execute; use tools.*, json, or re instead")
			}
		}
		if strings.HasPrefix(tok, "__") {
			return fmt.Errorf("access to dunder name %q is not allowed in execute", tok)
		}
		if i > 0 && tokens[i-1] == "." && strings.HasPrefix(tok, "_") {
			return fmt.Errorf("access to private attribute %q is not allowed in execute", tok)
		}
	}
	return nil
}

func scan(code string) []string {
	var out []string
	i := 0
	for i < len(code) {
		c := code[i]
		if c == '#' {
			for i < len(code) && code[i] != '\n' {
				i++
			}
			continue
		}
		if c == '\'' || c == '"' {
			q := c
			i++
			for i < len(code) && code[i] != q {
				if code[i] == '\\' && i+1 < len(code) {
					i += 2
					continue
				}
				i++
			}
			if i < len(code) {
				i++
			}
			continue
		}
		if unicode.IsLetter(rune(c)) || c == '_' {
			j := i + 1
			for j < len(code) {
				r := rune(code[j])
				if unicode.IsLetter(r) || unicode.IsDigit(r) || code[j] == '_' {
					j++
					continue
				}
				break
			}
			out = append(out, code[i:j])
			i = j
			continue
		}
		if c == '.' {
			out = append(out, ".")
		}
		i++
	}
	return out
}

type val struct {
	kind string
	b    bool
	n    float64
	s    string
	list []val
	dict map[string]val
}

func (v val) truth() bool {
	switch v.kind {
	case "nil":
		return false
	case "bool":
		return v.b
	case "num":
		return v.n != 0
	case "str":
		return v.s != ""
	case "list":
		return len(v.list) > 0
	case "dict":
		return len(v.dict) > 0
	default:
		return false
	}
}

func (v val) goValue() any {
	switch v.kind {
	case "bool":
		return v.b
	case "num":
		if v.n == float64(int(v.n)) {
			return int(v.n)
		}
		return v.n
	case "str":
		return v.s
	case "list":
		out := make([]any, len(v.list))
		for i, item := range v.list {
			out[i] = item.goValue()
		}
		return out
	case "dict":
		out := map[string]any{}
		for k, item := range v.dict {
			out[k] = item.goValue()
		}
		return out
	default:
		return nil
	}
}

type env struct {
	vars map[string]val
	call func(name string, args map[string]any) (val, error)
}

// Exec runs a restricted async-Python body. call handles await tools.*.
func Exec(code string, call func(name string, args map[string]any) (map[string]any, error)) (any, error) {
	if err := Validate(code); err != nil {
		return nil, err
	}
	p := &parser{lines: splitLines(code)}
	e := &env{vars: map[string]val{}, call: func(name string, args map[string]any) (val, error) {
		got, err := call(name, args)
		if err != nil {
			return val{}, err
		}
		return fromGo(got), nil
	}}
	result, err := p.block(e, 0)
	if err != nil {
		return nil, err
	}
	if result == nil {
		return nil, nil
	}
	return result.goValue(), nil
}

func fromGo(v any) val {
	switch item := v.(type) {
	case map[string]any:
		m := map[string]val{}
		for k, child := range item {
			m[k] = fromGo(child)
		}
		return val{kind: "dict", dict: m}
	case string:
		return val{kind: "str", s: item}
	case bool:
		return val{kind: "bool", b: item}
	case int:
		return val{kind: "num", n: float64(item)}
	case float64:
		return val{kind: "num", n: item}
	default:
		return val{kind: "nil"}
	}
}

type line struct {
	indent int
	text   string
}

func splitLines(code string) []line {
	raw := strings.Split(strings.ReplaceAll(code, "\t", "    "), "\n")
	var out []line
	for _, item := range raw {
		if strings.TrimSpace(item) == "" {
			continue
		}
		indent := 0
		for indent < len(item) && item[indent] == ' ' {
			indent++
		}
		out = append(out, line{indent: indent / 4, text: strings.TrimSpace(item)})
	}
	return out
}

type parser struct {
	lines []line
	i     int
}

func (p *parser) block(e *env, indent int) (*val, error) {
	var result *val
	for p.i < len(p.lines) {
		if p.lines[p.i].indent < indent {
			break
		}
		if p.lines[p.i].indent > indent {
			return nil, fmt.Errorf("unexpected indent")
		}
		cur := p.lines[p.i]
		p.i++
		text := cur.text
		switch {
		case text == "pass":
		case strings.HasPrefix(text, "return"):
			expr := strings.TrimSpace(strings.TrimPrefix(text, "return"))
			if expr == "" {
				v := val{kind: "nil"}
				return &v, nil
			}
			got, err := eval(expr, e)
			if err != nil {
				return nil, err
			}
			return &got, nil
		case strings.HasPrefix(text, "raise "):
			got, err := eval(strings.TrimPrefix(text, "raise "), e)
			if err != nil {
				return nil, err
			}
			return nil, fmt.Errorf("%v", got.goValue())
		case strings.HasPrefix(text, "while "):
			cond := strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(text, "while "), ":"))
			bodyAt := p.i
			for {
				ok, err := eval(cond, e)
				if err != nil {
					return nil, err
				}
				if !ok.truth() {
					p.skip(indent + 1)
					break
				}
				p.i = bodyAt
				ret, err := p.block(e, indent+1)
				if err != nil || ret != nil {
					return ret, err
				}
			}
		case strings.HasPrefix(text, "if "):
			cond := strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(text, "if "), ":"))
			ok, err := eval(cond, e)
			if err != nil {
				return nil, err
			}
			if ok.truth() {
				ret, err := p.block(e, indent+1)
				if err != nil || ret != nil {
					return ret, err
				}
			} else {
				p.skip(indent + 1)
			}
		case strings.Contains(text, "=") && !strings.Contains(text, "==") && !strings.Contains(text, "!=") && !strings.Contains(text, "<=") && !strings.Contains(text, ">="):
			name, rhs, _ := strings.Cut(text, "=")
			got, err := eval(strings.TrimSpace(rhs), e)
			if err != nil {
				return nil, err
			}
			e.vars[strings.TrimSpace(name)] = got
		default:
			if _, err := eval(strings.TrimRight(text, ":"), e); err != nil {
				return nil, err
			}
		}
		_ = result
	}
	return nil, nil
}

func (p *parser) skip(indent int) {
	for p.i < len(p.lines) && p.lines[p.i].indent >= indent {
		p.i++
	}
}

func eval(expr string, e *env) (val, error) {
	expr = strings.TrimSpace(expr)
	if strings.HasPrefix(expr, "await ") {
		return evalCall(strings.TrimSpace(strings.TrimPrefix(expr, "await ")), e, true)
	}
	if strings.HasPrefix(expr, "not ") {
		inner, err := eval(strings.TrimPrefix(expr, "not "), e)
		if err != nil {
			return val{}, err
		}
		return val{kind: "bool", b: !inner.truth()}, nil
	}
	if expr == "True" {
		return val{kind: "bool", b: true}, nil
	}
	if expr == "False" {
		return val{kind: "bool", b: false}, nil
	}
	if expr == "None" {
		return val{kind: "nil"}, nil
	}
	if len(expr) >= 2 && (expr[0] == '\'' || expr[0] == '"') && expr[len(expr)-1] == expr[0] {
		return val{kind: "str", s: expr[1 : len(expr)-1]}, nil
	}
	if n, err := strconv.ParseFloat(expr, 64); err == nil && !strings.ContainsAny(expr, "eE+") || regexp.MustCompile(`^-?[0-9]+(\.[0-9]+)?$`).MatchString(expr) {
		if n, err := strconv.ParseFloat(expr, 64); err == nil && regexp.MustCompile(`^-?[0-9]+(\.[0-9]+)?$`).MatchString(expr) {
			return val{kind: "num", n: n}, nil
		}
		_ = n
	}
	if strings.HasPrefix(expr, "{") && strings.HasSuffix(expr, "}") {
		return evalDict(expr, e)
	}
	if strings.HasPrefix(expr, "[") && strings.HasSuffix(expr, "]") && !strings.Contains(expr, "(") {
		return evalList(expr)
	}
	if name, ok := e.vars[expr]; ok && !strings.ContainsAny(expr, ".([") {
		return name, nil
	}
	if strings.Contains(expr, "(") {
		return evalCall(expr, e, false)
	}
	if strings.Contains(expr, "[") {
		return evalIndex(expr, e)
	}
	if strings.Contains(expr, ".") {
		return evalAttr(expr, e)
	}
	if v, ok := e.vars[expr]; ok {
		return v, nil
	}
	return val{}, fmt.Errorf("name %q is not defined", expr)
}

func evalDict(expr string, e *env) (val, error) {
	body := strings.TrimSpace(expr[1 : len(expr)-1])
	m := map[string]val{}
	if body == "" {
		return val{kind: "dict", dict: m}, nil
	}
	parts := splitTop(body, ',')
	for _, part := range parts {
		key, value, ok := strings.Cut(part, ":")
		if !ok {
			return val{}, fmt.Errorf("dict entry %q", part)
		}
		k, err := eval(strings.TrimSpace(key), e)
		if err != nil {
			return val{}, err
		}
		v, err := eval(strings.TrimSpace(value), e)
		if err != nil {
			return val{}, err
		}
		m[fmt.Sprint(k.goValue())] = v
	}
	return val{kind: "dict", dict: m}, nil
}

func evalList(expr string) (val, error) {
	return val{kind: "list"}, nil
}

func evalCall(expr string, e *env, awaited bool) (val, error) {
	open := strings.Index(expr, "(")
	if open < 0 || !strings.HasSuffix(expr, ")") {
		return eval(expr, e)
	}
	callee := strings.TrimSpace(expr[:open])
	argsrc := strings.TrimSpace(expr[open+1 : len(expr)-1])
	if callee == "json.dumps" {
		arg, err := eval(argsrc, e)
		if err != nil {
			return val{}, err
		}
		return val{kind: "str", s: dumpJSON(arg)}, nil
	}
	if callee == "json.loads" {
		arg, err := eval(argsrc, e)
		if err != nil {
			return val{}, err
		}
		return parseJSON(arg.s)
	}
	if strings.HasPrefix(callee, "tools.") {
		name := strings.TrimPrefix(callee, "tools.")
		arg := val{kind: "dict", dict: map[string]val{}}
		if argsrc != "" {
			got, err := eval(argsrc, e)
			if err != nil {
				return val{}, err
			}
			arg = got
		}
		raw, _ := arg.goValue().(map[string]any)
		if raw == nil {
			raw = map[string]any{}
		}
		_ = awaited
		return e.call(name, raw)
	}
	return val{}, fmt.Errorf("name %q is not defined", callee)
}

func evalIndex(expr string, e *env) (val, error) {
	open := strings.LastIndex(expr, "[")
	base, err := eval(expr[:open], e)
	if err != nil {
		return val{}, err
	}
	key, err := eval(expr[open+1:len(expr)-1], e)
	if err != nil {
		return val{}, err
	}
	if base.kind == "dict" {
		item, ok := base.dict[fmt.Sprint(key.goValue())]
		if !ok {
			return val{}, fmt.Errorf("missing key %v", key.goValue())
		}
		return item, nil
	}
	return val{}, fmt.Errorf("not indexable")
}

func evalAttr(expr string, e *env) (val, error) {
	if expr == "json.dumps" || expr == "json.loads" || strings.HasPrefix(expr, "tools.") {
		return val{kind: "str", s: expr}, nil
	}
	return val{}, fmt.Errorf("name %q is not defined", expr)
}

func splitTop(s string, sep rune) []string {
	var parts []string
	depth := 0
	start := 0
	in := byte(0)
	for i := 0; i < len(s); i++ {
		c := s[i]
		if in != 0 {
			if c == '\\' {
				i++
				continue
			}
			if c == in {
				in = 0
			}
			continue
		}
		if c == '\'' || c == '"' {
			in = c
			continue
		}
		if c == '{' || c == '[' || c == '(' {
			depth++
		} else if c == '}' || c == ']' || c == ')' {
			depth--
		} else if c == byte(sep) && depth == 0 {
			parts = append(parts, s[start:i])
			start = i + 1
		}
	}
	parts = append(parts, s[start:])
	return parts
}

func dumpJSON(v val) string {
	switch v.kind {
	case "dict":
		var b strings.Builder
		b.WriteByte('{')
		first := true
		for k, item := range v.dict {
			if !first {
				b.WriteByte(',')
			}
			first = false
			b.WriteString(strconv.Quote(k))
			b.WriteByte(':')
			b.WriteString(dumpJSON(item))
		}
		b.WriteByte('}')
		return b.String()
	case "str":
		return strconv.Quote(v.s)
	case "bool":
		if v.b {
			return "true"
		}
		return "false"
	case "num":
		return strconv.FormatFloat(v.n, 'f', -1, 64)
	case "nil":
		return "null"
	default:
		return "null"
	}
}

func parseJSON(s string) (val, error) {
	s = strings.TrimSpace(s)
	if strings.HasPrefix(s, "{") {
		s = strings.ReplaceAll(s, ":true", ": True")
		s = strings.ReplaceAll(s, ":false", ": False")
		s = strings.ReplaceAll(s, ":null", ": None")
		s = strings.ReplaceAll(s, ": true", ": True")
		s = strings.ReplaceAll(s, ": false", ": False")
		return evalDict(s, &env{vars: map[string]val{}})
	}
	return val{kind: "str", s: s}, nil
}
