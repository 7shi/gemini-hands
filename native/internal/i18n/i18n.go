package i18n

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

func Current() string { return current }

var current = DefaultLanguage

// Set selects zh or en. Anything else falls back to English.
func Set(language string) string {
	text := strings.ToLower(strings.TrimSpace(language))
	if text == "zh" || text == "en" {
		current = text
	} else {
		current = DefaultLanguage
	}
	return current
}

// Activate follows GEMINI_HANDS_LANG, then language in config.json, then English.
func Activate() string { return Set(peek()) }

// ApplyConfig uses the config language unless GEMINI_HANDS_LANG overrides it.
func ApplyConfig(language string) string {
	override := strings.ToLower(strings.TrimSpace(os.Getenv("GEMINI_HANDS_LANG")))
	if override == "zh" || override == "en" {
		return Set(override)
	}
	return Set(language)
}

func peek() string {
	override := strings.ToLower(strings.TrimSpace(os.Getenv("GEMINI_HANDS_LANG")))
	if override == "zh" || override == "en" {
		return override
	}
	return readConfigLanguage()
}

func readConfigLanguage() string {
	dir := strings.TrimSpace(os.Getenv("GEMINI_HANDS_HOME"))
	if dir == "" {
		dir = strings.TrimSpace(os.Getenv("GEMINI_SPACE_HOME"))
	}
	if dir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return DefaultLanguage
		}
		dir = filepath.Join(home, ".gemini-hands")
	}
	data, err := os.ReadFile(filepath.Join(dir, "config.json"))
	if err != nil {
		return DefaultLanguage
	}
	var raw map[string]any
	if json.Unmarshal(data, &raw) != nil {
		return DefaultLanguage
	}
	text := strings.ToLower(strings.TrimSpace(stringify(raw["language"])))
	if text == "zh" || text == "en" {
		return text
	}
	return DefaultLanguage
}

// T formats a message in the active language. Placeholders are {name}.
func T(key string, args map[string]any) string { return TLang("", key, args) }

// TLang formats a message in one language.
func TLang(language, key string, args map[string]any) string {
	lang := language
	if lang == "" {
		lang = current
	}
	table := enTable
	if lang != "en" {
		table = zhTable
	}
	text, ok := table[key]
	if !ok {
		text = zhTable[key]
		if text == "" {
			text = key
		}
	}
	if len(args) == 0 {
		return text
	}
	for name, value := range args {
		text = strings.ReplaceAll(text, "{"+name+"}", stringify(value))
	}
	return text
}

func stringify(v any) string {
	switch val := v.(type) {
	case string:
		return val
	case int:
		return strconv.Itoa(val)
	case int64:
		return strconv.FormatInt(val, 10)
	case nil:
		return ""
	default:
		return strings.Trim(strconv.Quote(strings.TrimSpace(toString(val))), `"`)
	}
}

func toString(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return ""
	}
	var s string
	if json.Unmarshal(b, &s) == nil {
		return s
	}
	return string(b)
}
