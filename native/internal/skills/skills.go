// Package skills builds the compact workspace index included in MCP instructions.
//
// It scans only <workspace>/AGENTS.md, <workspace>/CLAUDE.md, and
// <workspace>/.agents/skills/*/SKILL.md. Frontmatter name and description are
// sanitized because those files are untrusted. File bodies are never copied
// into the index.
package skills

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"unicode"

	"github.com/luckfu/gemini-hands/native/internal/guard"
	"github.com/luckfu/gemini-hands/native/internal/runtime"
)

const (
	// MaxSkills is the most skills kept in the index.
	MaxSkills = 200
	// InstructionBudget is the UTF-8 byte cap for the whole initialize text.
	InstructionBudget  = 8192
	maxSkillsJSONBytes = 56 * 1024
	nameLimit          = 64
	descriptionLimit   = 160
	frontmatterBytes   = 8192
	noDescription      = "(no description)"
)

var (
	errSkip = errors.New("skip")
	ansi    = regexp.MustCompile(`\x1b\[[0-?]*[ -/]*[@-~]`)

	cacheMu sync.Mutex
	cache   = map[string]Index{}
)

// Convention is one project convention file at the workspace root.
type Convention struct {
	Name string `json:"name"`
	Path string `json:"path"`
}

// Skill is one indexed SKILL.md, without its body.
type Skill struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	Path        string `json:"path"`
}

// Index is the cached capability list for one workspace.
type Index struct {
	Workspace   string       `json:"workspace"`
	Conventions []Convention `json:"conventions"`
	Skills      []Skill      `json:"skills"`
	Omitted     int          `json:"omitted"`
	stamp       string
}

// JSON encodes the index without HTML escaping and without the cache stamp,
// keeping the payload within maxSkillsJSONBytes by moving trailing entries into Omitted.
func (idx Index) JSON() (string, error) {
	return idx.jsonWithin(maxSkillsJSONBytes)
}

func (idx Index) jsonWithin(limit int) (string, error) {
	out, err := encodeIndex(idx)
	if err != nil {
		return "", err
	}
	if len(out) <= limit || len(idx.Skills) == 0 {
		return out, nil
	}
	lo, hi := 0, len(idx.Skills)
	best := ""
	for lo <= hi {
		mid := lo + (hi-lo)/2
		trimmed := idx
		trimmed.Skills = idx.Skills[:mid]
		trimmed.Omitted = idx.Omitted + (len(idx.Skills) - mid)
		cand, cErr := encodeIndex(trimmed)
		if cErr != nil {
			return "", cErr
		}
		if len(cand) <= limit {
			best = cand
			lo = mid + 1
		} else {
			hi = mid - 1
		}
	}
	if best != "" {
		return best, nil
	}
	trimmed := idx
	trimmed.Skills = []Skill{}
	trimmed.Omitted = idx.Omitted + len(idx.Skills)
	return encodeIndex(trimmed)
}

func encodeIndex(idx Index) (string, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(idx); err != nil {
		return "", err
	}
	return strings.TrimRight(buf.String(), "\n"), nil
}

// Load returns the cached index, rebuilding it when a convention file or
// SKILL.md mtime changes. Callers other than instructions and list_skills
// should not use this.
func Load(root string) Index {
	root = runtime.Canonical(root)
	cacheMu.Lock()
	defer cacheMu.Unlock()
	if found, ok := cache[root]; ok && found.stamp == stamp(root) {
		return found
	}
	fresh := scan(root)
	cache[root] = fresh
	return fresh
}

// Render appends the index to static. The workspace root and convention files
// stay ahead of skills. budget is a UTF-8 byte cap for the whole string.
func Render(static, workspace string, index Index) string {
	return render(static, workspace, index, InstructionBudget)
}

func render(static, workspace string, index Index, budget int) string {
	var chunks []string
	chunks = append(chunks, static, "Workspace root: "+workspace+"\n")
	if len(index.Conventions) > 0 {
		chunks = append(chunks, "\n")
		for _, item := range index.Conventions {
			chunks = append(chunks, item.Name+": "+item.Path+" — project convention; read this file before acting.\n")
		}
	}
	base := strings.Join(chunks, "")
	if len(index.Skills) == 0 && index.Omitted == 0 {
		return base
	}
	header := "\nSkills:\n"
	lines := make([]string, len(index.Skills))
	for i, item := range index.Skills {
		lines[i] = item.Name + " — " + item.Description + " — " + item.Path + "\n"
	}
	prefix := base + header
	fits := func(text string) bool { return len(text) <= budget }
	var shown []string
	for i, line := range lines {
		rest := len(lines) - i - 1 + index.Omitted
		tail := ""
		if rest > 0 {
			tail = overflow(rest)
		}
		if fits(prefix + strings.Join(shown, "") + line + tail) {
			shown = append(shown, line)
			continue
		}
		note := overflow(len(lines) - i + index.Omitted)
		if fits(prefix + strings.Join(shown, "") + note) {
			return prefix + strings.Join(shown, "") + note
		}
		if fits(base + strings.Join(shown, "") + note) {
			return base + strings.Join(shown, "") + note
		}
		if fits(base + note) {
			return base + note
		}
		return base
	}
	if index.Omitted > 0 {
		note := overflow(index.Omitted)
		if fits(prefix + strings.Join(shown, "") + note) {
			return prefix + strings.Join(shown, "") + note
		}
		if fits(base + strings.Join(shown, "") + note) {
			return base + strings.Join(shown, "") + note
		}
		if fits(base + note) {
			return base + note
		}
		return base
	}
	return prefix + strings.Join(shown, "")
}

func overflow(count int) string {
	return fmt.Sprintf("… and %d more skills, call list_skills\n", count)
}

func scan(root string) Index {
	conventions := make([]Convention, 0)
	for _, name := range []string{"AGENTS.md", "CLAUDE.md"} {
		if item, ok := convention(filepath.Join(root, name), name, root); ok {
			conventions = append(conventions, item)
		}
	}
	skills, omitted := collectSkills(root)
	if skills == nil {
		skills = []Skill{}
	}
	return Index{
		Workspace:   root,
		Conventions: conventions,
		Skills:      skills,
		Omitted:     omitted,
		stamp:       stamp(root),
	}
}

func convention(path, name, root string) (Convention, bool) {
	allowed, err := allow(root, path)
	if err != nil || !isRegular(allowed) || !singleLine(allowed) {
		return Convention{}, false
	}
	return Convention{Name: name, Path: allowed}, true
}

func collectSkills(root string) ([]Skill, int) {
	skillsDir := filepath.Join(root, ".agents", "skills")
	allowedDir, err := allow(root, skillsDir)
	if err != nil {
		return []Skill{}, 0
	}
	info, err := os.Stat(allowedDir)
	if err != nil || !info.IsDir() {
		return []Skill{}, 0
	}
	entries, err := os.ReadDir(allowedDir)
	if err != nil {
		return []Skill{}, 0
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
	found := make([]Skill, 0)
	for _, entry := range entries {
		child, err := allow(root, filepath.Join(allowedDir, entry.Name()))
		if err != nil {
			continue
		}
		childInfo, err := os.Stat(child)
		if err != nil || !childInfo.IsDir() {
			continue
		}
		skillPath, err := allow(root, filepath.Join(child, "SKILL.md"))
		if err != nil || !isRegular(skillPath) || !singleLine(skillPath) {
			continue
		}
		text, err := readHead(skillPath)
		rawName, rawDescription := "", ""
		if err == nil {
			if meta := parseFrontmatter(text); meta != nil {
				rawName = meta["name"]
				rawDescription = meta["description"]
			}
		}
		skillName := sanitizeField(rawName, nameLimit)
		if skillName == "" {
			skillName = sanitizeField(entry.Name(), nameLimit)
		}
		if skillName == "" || !singleLine(skillName) {
			continue
		}
		description := sanitizeField(rawDescription, descriptionLimit)
		if description == "" {
			description = noDescription
		}
		found = append(found, Skill{Name: skillName, Description: description, Path: skillPath})
	}
	sort.SliceStable(found, func(i, j int) bool { return found[i].Name < found[j].Name })
	omitted := 0
	if len(found) > MaxSkills {
		omitted = len(found) - MaxSkills
		found = found[:MaxSkills]
	}
	return found, omitted
}

func stamp(root string) string {
	var b strings.Builder
	writeSig(&b, filepath.Join(root, "AGENTS.md"))
	writeSig(&b, filepath.Join(root, "CLAUDE.md"))
	skillsDir := filepath.Join(root, ".agents", "skills")
	writeSig(&b, skillsDir)
	allowed, err := allow(root, skillsDir)
	if err != nil {
		return b.String()
	}
	info, err := os.Stat(allowed)
	if err != nil || !info.IsDir() {
		return b.String()
	}
	entries, err := os.ReadDir(allowed)
	if err != nil {
		return b.String()
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
	for _, entry := range entries {
		b.WriteString(entry.Name())
		b.WriteByte(0)
		writeSig(&b, filepath.Join(allowed, entry.Name(), "SKILL.md"))
	}
	return b.String()
}

func writeSig(b *strings.Builder, path string) {
	info, err := os.Lstat(path)
	if err != nil {
		b.WriteString("missing\n")
		return
	}
	fmt.Fprintf(b, "%d %d %d", info.Mode()&os.ModeType, info.ModTime().UnixNano(), info.Size())
	if info.Mode()&os.ModeSymlink != 0 {
		if target, statErr := os.Stat(path); statErr == nil {
			fmt.Fprintf(b, " -> %d %d", target.ModTime().UnixNano(), target.Size())
		}
	}
	b.WriteByte('\n')
}

func allow(root, raw string) (string, error) {
	if strings.TrimSpace(raw) == "" {
		return "", errSkip
	}
	cleaned := runtime.Canonical(raw)
	if guard.IsSensitive(cleaned) || guard.IsSensitive(raw) {
		return "", errSkip
	}
	canonRoot := runtime.Canonical(root)
	if cleaned != canonRoot && !runtime.Within(cleaned, canonRoot) {
		return "", errSkip
	}
	return cleaned, nil
}

func isRegular(path string) bool {
	info, err := os.Stat(path)
	if err != nil {
		return false
	}
	return info.Mode().IsRegular()
}

func readHead(path string) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	buf := make([]byte, frontmatterBytes)
	n, err := file.Read(buf)
	if err != nil && err != io.EOF {
		return "", err
	}
	return string(buf[:n]), nil
}

func singleLine(text string) bool {
	return !strings.ContainsAny(text, "\n\r\x00")
}

func sanitizeField(text string, limit int) string {
	text = ansi.ReplaceAllString(text, "")
	var b strings.Builder
	for _, r := range text {
		switch r {
		case '\n', '\r', '\t':
			b.WriteByte(' ')
		case '—', '–':
			b.WriteByte('-')
		default:
			if unicode.IsControl(r) || unicode.In(r, unicode.Cf, unicode.Cs, unicode.Co, unicode.Cn) {
				continue
			}
			b.WriteRune(r)
		}
	}
	collapsed := strings.Join(strings.Fields(b.String()), " ")
	runes := []rune(collapsed)
	if len(runes) <= limit {
		return collapsed
	}
	return strings.TrimRightFunc(string(runes[:limit-1]), unicode.IsSpace) + "…"
}

func parseFrontmatter(text string) map[string]string {
	text = strings.TrimPrefix(text, "\uFEFF")
	lines := splitLines(text)
	if len(lines) == 0 || strings.TrimSpace(lines[0]) != "---" {
		return nil
	}
	data := map[string]string{}
	index := 1
	for index < len(lines) {
		line := lines[index]
		if strings.TrimSpace(line) == "---" {
			return data
		}
		if strings.TrimSpace(line) == "" || strings.HasPrefix(strings.TrimLeft(line, " \t"), "#") || (len(line) > 0 && (line[0] == ' ' || line[0] == '\t')) || !strings.Contains(line, ":") {
			index++
			continue
		}
		key, raw, _ := strings.Cut(line, ":")
		key = strings.TrimSpace(key)
		value, next := takeValue(lines, index, strings.TrimSpace(raw))
		index = next
		if key != "" {
			if _, exists := data[key]; !exists {
				data[key] = value
			}
		}
	}
	return nil
}

func takeValue(lines []string, index int, raw string) (string, int) {
	switch raw {
	case ">", ">-", ">+", "|", "|-", "|+":
		return block(lines, index+1)
	}
	if raw == "" && index+1 < len(lines) {
		next := lines[index+1]
		if next != "" && (next[0] == ' ' || next[0] == '\t') {
			return block(lines, index+1)
		}
	}
	return unquote(raw), index + 1
}

func block(lines []string, index int) (string, int) {
	parts := []string{}
	for index < len(lines) {
		line := lines[index]
		if strings.TrimSpace(line) == "---" {
			break
		}
		if strings.TrimSpace(line) != "" && (line[0] != ' ' && line[0] != '\t') {
			break
		}
		if trimmed := strings.TrimSpace(line); trimmed != "" {
			parts = append(parts, trimmed)
		}
		index++
	}
	return strings.Join(parts, " "), index
}

func unquote(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	if raw[0] == '"' || raw[0] == '\'' {
		quote := raw[0]
		var out strings.Builder
		escaped := false
		for i := 1; i < len(raw); i++ {
			char := raw[i]
			if escaped {
				if quote == '"' && (char == 'n' || char == 't') {
					out.WriteByte(' ')
				} else if char == quote || char == '\\' {
					out.WriteByte(char)
				} else {
					out.WriteByte(char)
				}
				escaped = false
				continue
			}
			if char == '\\' && quote == '"' {
				escaped = true
				continue
			}
			if char == quote {
				return out.String()
			}
			out.WriteByte(char)
		}
		return out.String()
	}
	if before, _, ok := strings.Cut(raw, " #"); ok {
		return strings.TrimRight(before, " \t")
	}
	return raw
}

func splitLines(text string) []string {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	text = strings.ReplaceAll(text, "\r", "\n")
	lines := strings.Split(text, "\n")
	if len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	return lines
}
