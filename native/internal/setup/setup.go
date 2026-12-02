package setup

import (
	"os/exec"
	"regexp"
	"strconv"
	"strings"

	"github.com/luckfu/gemini-hands/native/internal/config"
	"github.com/luckfu/gemini-hands/native/internal/i18n"
)

// Result is what the setup UI returns.
type Result struct {
	Config  config.Config
	Start   bool
	Created bool
	Token   string
	Path    string
}

var httpsURL = regexp.MustCompile(`https://[A-Za-z0-9._:-]+`)

// FromForm validates the same fields as the Python setup screen.
func FromForm(connect, portText, publicURL, workspace, language string, hold int) (config.Config, error) {
	port, err := strconv.Atoi(strings.TrimSpace(portText))
	if err != nil {
		return config.Config{}, &config.Error{Msg: i18n.TLang(language, "err.port_int", nil)}
	}
	url := strings.TrimSpace(publicURL)
	if connect == "public" && url == "" {
		return config.Config{}, &config.Error{Msg: i18n.TLang(language, "missing_url.public", nil)}
	}
	var public any
	if connect != "local" && url != "" {
		public = url
	}
	if hold == 0 {
		hold = config.DefaultHold
	}
	if language == "" {
		language = i18n.Current()
	}
	raw := map[string]any{
		"connect": connect, "listenPort": port, "publicBaseUrl": public,
		"holdMs": hold, "workspace": workspace, "language": language,
	}
	return parseMap(raw)
}

func parseMap(raw map[string]any) (config.Config, error) {
	// Reuse Parse by encoding. nil publicBaseUrl must be omitted or null.
	body := "{"
	body += `"connect":` + quote(str(raw["connect"])) + ","
	body += `"listenPort":` + strconv.Itoa(raw["listenPort"].(int)) + ","
	body += `"holdMs":` + strconv.Itoa(raw["holdMs"].(int)) + ","
	body += `"workspace":` + quote(str(raw["workspace"])) + ","
	body += `"language":` + quote(str(raw["language"]))
	if raw["publicBaseUrl"] != nil && str(raw["publicBaseUrl"]) != "" {
		body += `,"publicBaseUrl":` + quote(str(raw["publicBaseUrl"]))
	}
	body += "}"
	return config.Parse([]byte(body))
}

// Preview is the live summary under the form.
func Preview(connect, portText, publicURL, workspace, language string) string {
	port, err := strconv.Atoi(strings.TrimSpace(portText))
	if err != nil {
		return i18n.TLang(language, "preview.port_int", nil)
	}
	host := "127.0.0.1"
	if connect == "public" {
		host = "0.0.0.0"
	}
	work, err := config.ExpandWorkspace(workspace)
	if err != nil {
		return err.Error()
	}
	lines := []string{
		i18n.TLang(language, "preview.listen", map[string]any{"host": host, "port": port}),
		i18n.TLang(language, "preview.local_client", map[string]any{"port": port}),
		i18n.TLang(language, "preview.workspace", map[string]any{"work": work}),
	}
	if connect == "local" {
		lines = append(lines, i18n.TLang(language, "preview.gemini_no", nil))
		return strings.Join(lines, "\n")
	}
	shown := publicHost(publicURL)
	if shown != "" {
		lines = append(lines, i18n.TLang(language, "preview.gemini_url", map[string]any{"url": shown}))
		if connect == "cloudflare" && strings.Contains(shown, "trycloudflare.com") {
			lines = append(lines, i18n.TLang(language, "preview.cloudflare_temp", nil))
		}
	} else if connect == "cloudflare" {
		lines = append(lines, i18n.TLang(language, "preview.cloudflare_auto", nil))
	} else if connect == "tailscale" {
		lines = append(lines, i18n.TLang(language, "preview.tailscale_auto", nil))
	} else {
		lines = append(lines, i18n.TLang(language, "preview.need_https", nil))
	}
	return strings.Join(lines, "\n")
}

// ClientLines is the summary printed after saving.
func ClientLines(cfg config.Config) []string {
	return strings.Split(Preview(cfg.Connect, strconv.Itoa(cfg.ListenPort), cfg.PublicBaseURL, cfg.Workspace, cfg.Language), "\n")
}

func publicHost(value string) string {
	text := strings.TrimRight(strings.TrimSpace(value), "/")
	if strings.HasSuffix(text, "/mcp") {
		text = text[:len(text)-4]
	}
	if !strings.HasPrefix(strings.ToLower(text), "https://") {
		return ""
	}
	return text
}

// FirstHTTPS finds the first https URL, optionally preferring a substring.
func FirstHTTPS(text, prefer string) string {
	found := httpsURL.FindAllString(text, -1)
	if prefer != "" {
		for _, url := range found {
			if strings.Contains(url, prefer) {
				return strings.TrimRight(url, ".,)")
			}
		}
		return ""
	}
	if len(found) == 0 {
		return ""
	}
	return strings.TrimRight(found[0], ".,)")
}

// DetectPublicURL asks tailscale for a current Funnel URL.
func DetectPublicURL(connect string) string {
	if connect != "tailscale" {
		return ""
	}
	var b strings.Builder
	for _, args := range [][]string{{"tailscale", "funnel", "status"}, {"tailscale", "serve", "status"}} {
		cmd := exec.Command(args[0], args[1:]...)
		out, _ := cmd.CombinedOutput()
		b.Write(out)
		b.WriteByte('\n')
	}
	return FirstHTTPS(b.String(), "")
}

func quote(s string) string { return `"` + strings.ReplaceAll(s, `"`, `\"`) + `"` }
func str(v any) string      { s, _ := v.(string); return s }
