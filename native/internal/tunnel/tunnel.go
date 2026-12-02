package tunnel

import (
	"bufio"
	"encoding/json"
	"net"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"time"

	"github.com/luckfu/gemini-hands/native/internal/config"
	"github.com/luckfu/gemini-hands/native/internal/i18n"
	"github.com/luckfu/gemini-hands/native/internal/instance"
)

var (
	tryCloudflare = regexp.MustCompile(`(?i)https://[a-z0-9-]+\.trycloudflare\.com`)
	tsNet         = regexp.MustCompile(`https://[A-Za-z0-9.-]+\.ts\.net(?::\d+)?`)
	notNamed      = map[string]struct{}{
		"cloudflare.com": {}, "www.cloudflare.com": {}, "developers.cloudflare.com": {},
	}
)

// Handle is a quick-tunnel process.
type Handle struct {
	URL string
	cmd *exec.Cmd
}

// Close stops the tunnel process.
func (h *Handle) Close() {
	if h == nil || h.cmd == nil || h.cmd.Process == nil {
		return
	}
	_ = h.cmd.Process.Signal(os.Interrupt)
	done := make(chan struct{})
	go func() {
		_, _ = h.cmd.Process.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		_ = h.cmd.Process.Kill()
	}
}

// TryCloudflareURL extracts a quick-tunnel hostname.
func TryCloudflareURL(text string) string {
	found := tryCloudflare.FindString(text)
	return found
}

// Named reports whether url is a stable hostname rather than trycloudflare.
func Named(raw string) bool {
	if strings.TrimSpace(raw) == "" {
		return false
	}
	u, err := parseHost(raw)
	if err != nil || u == "" {
		return false
	}
	if _, skip := notNamed[u]; skip || strings.HasSuffix(u, ".trycloudflare.com") {
		return false
	}
	return true
}

func parseHost(raw string) (string, error) {
	if !strings.Contains(raw, "://") {
		raw = "https://" + raw
	}
	return splitHost(raw)
}

func splitHost(raw string) (string, error) {
	rest := raw
	if i := strings.Index(rest, "://"); i >= 0 {
		rest = rest[i+3:]
	}
	rest = strings.Split(rest, "/")[0]
	rest = strings.Split(rest, "?")[0]
	if h, _, ok := strings.Cut(rest, ":"); ok && !strings.HasPrefix(rest, "[") {
		return strings.ToLower(h), nil
	}
	return strings.ToLower(strings.Trim(rest, "[]")), nil
}

// NeedsAutoTunnel is true for Cloudflare mode without a named host.
func NeedsAutoTunnel(cfg config.Config) bool {
	return cfg.Connect == "cloudflare" && !Named(cfg.PublicBaseURL)
}

// NeedsFunnel is true for Tailscale mode.
func NeedsFunnel(cfg config.Config) bool { return cfg.Connect == "tailscale" }

// FindTailscale locates the tailscale binary.
func FindTailscale() string {
	if path, err := exec.LookPath("tailscale"); err == nil {
		return path
	}
	mac := "/Applications/Tailscale.app/Contents/MacOS/Tailscale"
	if info, err := os.Stat(mac); err == nil && !info.IsDir() {
		return mac
	}
	return ""
}

// RequireTools fails when the selected mode's binary is missing.
func RequireTools(cfg config.Config) error {
	if NeedsFunnel(cfg) && FindTailscale() == "" {
		return &config.Error{Msg: i18n.T("err.no_tailscale", map[string]any{"install": i18n.T("install.tailscale", nil)})}
	}
	if NeedsAutoTunnel(cfg) {
		if _, err := exec.LookPath("cloudflared"); err != nil {
			return &config.Error{Msg: i18n.T("err.no_cloudflared", map[string]any{"install": i18n.T("install.cloudflared", nil)})}
		}
	}
	return nil
}

// FunnelURLFromText finds a ts.net URL.
func FunnelURLFromText(text string) string { return tsNet.FindString(text) }

// FunnelURLFromStatus reads `tailscale funnel status --json`.
func FunnelURLFromStatus(data any) string {
	obj, ok := data.(map[string]any)
	if !ok {
		raw, _ := json.Marshal(data)
		return FunnelURLFromText(string(raw))
	}
	web, ok := obj["Web"].(map[string]any)
	if !ok {
		raw, _ := json.Marshal(data)
		return FunnelURLFromText(string(raw))
	}
	for key := range web {
		key = strings.TrimSpace(key)
		if key == "" {
			continue
		}
		host, port, ok := strings.Cut(key, ":")
		if !ok {
			host, port = key, "443"
		}
		if host == "" {
			continue
		}
		if port != "" && port != "443" {
			return "https://" + host + ":" + port
		}
		return "https://" + host
	}
	raw, _ := json.Marshal(data)
	return FunnelURLFromText(string(raw))
}

// EnableFunnel runs `tailscale funnel --bg --yes <port>` and returns the https URL.
func EnableFunnel(port int) (string, error) {
	path := FindTailscale()
	if path == "" {
		return "", &config.Error{Msg: i18n.T("err.no_tailscale", map[string]any{"install": i18n.T("install.tailscale", nil)})}
	}
	_ = os.MkdirAll(config.Dir(), 0o700)
	logPath := config.Dir() + "/tailscale.log"
	run := func(args ...string) (string, int, error) {
		cmd := exec.Command(path, args...)
		out, err := cmd.CombinedOutput()
		code := 0
		if cmd.ProcessState != nil {
			code = cmd.ProcessState.ExitCode()
		}
		f, ferr := os.OpenFile(logPath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
		if ferr == nil {
			_, _ = f.WriteString("$ " + path + " " + strings.Join(args, " ") + "\n" + string(out) + "\n")
			_ = f.Close()
		}
		if err != nil && code == 0 {
			code = 1
		}
		return string(out), code, err
	}
	status, code, err := run("status")
	if err != nil && status == "" {
		return "", &config.Error{Msg: i18n.T("err.tailscale_call", map[string]any{"error": err.Error()})}
	}
	if code != 0 {
		return "", &config.Error{Msg: i18n.T("err.funnel_not_ready", map[string]any{"detail": strings.TrimSpace(status)})}
	}
	if regexp.MustCompile(`(?i)logged out`).MatchString(status) {
		return "", &config.Error{Msg: i18n.T("err.tailscale_logged_out", nil)}
	}
	started, code, err := run("funnel", "--bg", "--yes", itoa(port))
	if err != nil && started == "" {
		return "", &config.Error{Msg: i18n.T("err.funnel_failed", map[string]any{"error": err.Error()})}
	}
	if code != 0 {
		return "", &config.Error{Msg: funnelFailed(started)}
	}
	if url := FunnelURLFromText(started); url != "" {
		return url, nil
	}
	raw, code, _ := run("funnel", "status", "--json")
	if code == 0 {
		var parsed any
		if json.Unmarshal([]byte(raw), &parsed) == nil {
			if url := FunnelURLFromStatus(parsed); url != "" {
				return url, nil
			}
		}
	}
	text, _, _ := run("funnel", "status")
	if url := FunnelURLFromText(text); url != "" {
		return url, nil
	}
	return "", &config.Error{Msg: i18n.T("err.funnel_no_url", nil)}
}

func funnelFailed(detail string) string {
	text := strings.TrimSpace(detail)
	lower := strings.ToLower(text)
	if strings.Contains(lower, "funnel") && (strings.Contains(lower, "disabled") || strings.Contains(lower, "not enabled") || strings.Contains(lower, "access denied") || strings.Contains(lower, "acl")) {
		return i18n.T("err.funnel_acl", nil)
	}
	if text != "" {
		return i18n.T("err.funnel_failed", map[string]any{"error": text})
	}
	return i18n.T("err.funnel_failed_plain", nil)
}

// StartQuickTunnel runs cloudflared until a trycloudflare URL appears.
func StartQuickTunnel(port int) (*Handle, error) {
	path, err := exec.LookPath("cloudflared")
	if err != nil {
		return nil, &config.Error{Msg: i18n.T("err.no_cloudflared", map[string]any{"install": i18n.T("install.cloudflared", nil)})}
	}
	_ = os.MkdirAll(config.Dir(), 0o700)
	logPath := config.Dir() + "/cloudflared.log"
	cmd := exec.Command(path, "tunnel", "--url", "http://127.0.0.1:"+itoa(port), "--no-autoupdate")
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	cmd.Stderr = cmd.Stdout
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	found := make(chan string, 1)
	go func() {
		log, _ := os.OpenFile(logPath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
		defer func() {
			if log != nil {
				_ = log.Close()
			}
		}()
		sc := bufio.NewScanner(stdout)
		for sc.Scan() {
			line := sc.Text()
			if log != nil {
				_, _ = log.WriteString(line + "\n")
			}
			if url := TryCloudflareURL(line); url != "" {
				select {
				case found <- url:
				default:
				}
				return
			}
		}
		found <- ""
	}()
	select {
	case url := <-found:
		if url == "" {
			_ = cmd.Process.Kill()
			return nil, &config.Error{Msg: i18n.T("err.no_trycloudflare", nil)}
		}
		return &Handle{URL: url, cmd: cmd}, nil
	case <-time.After(45 * time.Second):
		_ = cmd.Process.Kill()
		return nil, &config.Error{Msg: i18n.T("err.tunnel_timeout", nil)}
	}
}

// Prepare checks tools and opens a tunnel or funnel. The caller listens on the returned port.
func Prepare(cfg config.Config) (config.Config, *Handle, error) {
	if err := RequireTools(cfg); err != nil {
		return cfg, nil, err
	}
	if live := instance.Find(&cfg); live != nil && live.PID != os.Getpid() {
		return cfg, nil, &instance.AlreadyRunning{Live: *live}
	}
	port, holder, err := claimPort(listenHost(cfg), cfg.ListenPort)
	if err != nil {
		return cfg, nil, err
	}
	if port != cfg.ListenPort {
		extra := ""
		if holder != "" {
			if cfg.Language == "en" {
				extra = " (" + holder + ")"
			} else {
				extra = "（" + holder + "）"
			}
		}
		os.Stdout.WriteString(i18n.TLang(cfg.Language, "cli.port_in_use", map[string]any{
			"preferred": cfg.ListenPort, "extra": extra, "port": port,
		}) + "\n")
		cfg.ListenPort = port
	}
	var handle *Handle
	if NeedsAutoTunnel(cfg) {
		opened, err := StartQuickTunnel(cfg.ListenPort)
		if err != nil {
			return cfg, nil, err
		}
		normalized, err := normalize(opened.URL)
		if err != nil {
			opened.Close()
			return cfg, nil, err
		}
		cfg.PublicBaseURL = normalized
		handle = opened
	} else if NeedsFunnel(cfg) {
		url, err := EnableFunnel(cfg.ListenPort)
		if err != nil {
			return cfg, nil, err
		}
		normalized, err := normalize(url)
		if err != nil {
			return cfg, nil, err
		}
		cfg.PublicBaseURL = normalized
	}
	if _, err := config.Write(cfg); err != nil {
		if handle != nil {
			handle.Close()
		}
		return cfg, nil, err
	}
	return cfg, handle, nil
}

func listenHost(cfg config.Config) string {
	if cfg.ListenHost != "" {
		return cfg.ListenHost
	}
	if cfg.Connect == "public" {
		return "0.0.0.0"
	}
	return "127.0.0.1"
}

func claimPort(host string, preferred int) (int, string, error) {
	if pid := instance.ListenerPID(preferred); pid != 0 && pid != os.Getpid() && instance.IsOurs(pid) {
		return 0, "", &instance.AlreadyRunning{Live: instance.Live{PID: pid, ListenHost: host, ListenPort: preferred, MCPURLs: []string{"http://127.0.0.1:" + itoa(preferred) + "/mcp"}}}
	}
	holder := ""
	for port := preferred; port < preferred+30 && port <= 65535; port++ {
		ln, err := net.Listen("tcp", host+":"+itoa(port))
		if err != nil {
			if port == preferred {
				holder = host + ":" + itoa(port)
			}
			continue
		}
		_ = ln.Close()
		if port == preferred {
			return port, "", nil
		}
		return port, holder, nil
	}
	return 0, "", &config.Error{Msg: i18n.T("err.ports_busy", map[string]any{"preferred": preferred, "holder": holder})}
}

func normalize(raw string) (string, error) {
	body, err := json.Marshal(map[string]any{
		"connect": "public", "listenPort": 7676, "publicBaseUrl": raw, "workspace": "~",
	})
	if err != nil {
		return "", err
	}
	cfg, err := config.Parse(body)
	if err != nil {
		return "", err
	}
	return cfg.PublicBaseURL, nil
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var buf [16]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	return string(buf[i:])
}
