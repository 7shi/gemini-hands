package tunnel

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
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

// Handle is a managed cloudflared tunnel process.
type Handle struct {
	URL        string
	TargetPort int
	Warning    string
	Rules      []IngressRule
	Binary     CloudflaredInfo

	cmd       *exec.Cmd
	done      chan error
	closeOnce sync.Once
}

// Done returns a channel closed when the tunnel process exits (with its Wait error, if any).
func (h *Handle) Done() <-chan error {
	if h == nil {
		return nil
	}
	return h.done
}

// PID returns the underlying cloudflared PID, or 0 if unavailable.
func (h *Handle) PID() int {
	if h == nil || h.cmd == nil || h.cmd.Process == nil {
		return 0
	}
	return h.cmd.Process.Pid
}

// Close stops the tunnel process.
func (h *Handle) Close() {
	if h == nil || h.cmd == nil || h.cmd.Process == nil {
		return
	}
	h.closeOnce.Do(func() {
		if err := h.cmd.Process.Signal(os.Interrupt); err != nil {
			_ = h.cmd.Process.Kill()
		}
		if h.done != nil {
			select {
			case <-h.done:
			case <-time.After(5 * time.Second):
				_ = h.cmd.Process.Kill()
				select {
				case <-h.done:
				case <-time.After(1 * time.Second):
				}
			}
			return
		}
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
	})
}

// TryCloudflareURL extracts a quick-tunnel URL while ignoring reserved API/marketing subdomains.
func TryCloudflareURL(text string) string {
	for _, match := range tryCloudflare.FindAllString(text, -1) {
		lower := strings.ToLower(match)
		if lower == "https://api.trycloudflare.com" || lower == "https://www.trycloudflare.com" {
			continue
		}
		return lower
	}
	return ""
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

// RequireTools fails when the selected mode's binary is missing or invalid.
func RequireTools(cfg config.Config) error {
	if NeedsFunnel(cfg) && FindTailscale() == "" {
		return &config.Error{Msg: i18n.T("err.no_tailscale", map[string]any{"install": i18n.T("install.tailscale", nil)})}
	}
	if cfg.Connect == "cloudflare" {
		if envPath := strings.TrimSpace(os.Getenv("GEMINI_HANDS_CLOUDFLARED")); envPath != "" && !isRegularFile(envPath) {
			return &config.Error{Msg: "GEMINI_HANDS_CLOUDFLARED points to missing file: " + envPath}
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

// QuickTunnelOptions configures StartQuickTunnelWithOptions.
type QuickTunnelOptions struct {
	Port      int
	Binary    string
	Protocol  string
	ProxyURL  string
	Timeout   time.Duration
	LogPath   string
	StatusOut io.Writer
}

// StartQuickTunnel runs cloudflared until a trycloudflare URL appears.
func StartQuickTunnel(port int) (*Handle, error) {
	return StartQuickTunnelWithOptions(context.Background(), QuickTunnelOptions{
		Port:      port,
		Protocol:  strings.TrimSpace(os.Getenv("GEMINI_HANDS_TUNNEL_PROTOCOL")),
		ProxyURL:  strings.TrimSpace(os.Getenv("GEMINI_HANDS_TUNNEL_PROXY")),
		StatusOut: os.Stdout,
	})
}

// StartQuickTunnelWithOptions runs `cloudflared tunnel --url ... --no-autoupdate` with protocol
// and proxy support until a trycloudflare.com URL appears, draining output continuously until EOF.
func StartQuickTunnelWithOptions(ctx context.Context, opts QuickTunnelOptions) (*Handle, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if opts.Port < 1 || opts.Port > 65535 {
		return nil, &config.Error{Msg: fmt.Sprintf("port must be from 1 to 65535, got %d", opts.Port)}
	}
	protocol, err := NormalizeProtocol(opts.Protocol)
	if err != nil {
		return nil, err
	}
	proxyURL, err := NormalizeProxyURL(opts.ProxyURL)
	if err != nil {
		return nil, err
	}

	var binInfo CloudflaredInfo
	if strings.TrimSpace(opts.Binary) != "" {
		binInfo = CloudflaredInfo{Path: opts.Binary, Source: "explicit"}
	} else {
		var ensureErr error
		binInfo, ensureErr = EnsureCloudflared(ctx, EnsureOptions{
			AutoDownload: true,
			ProxyURL:     proxyURL,
			StatusOut:    opts.StatusOut,
		})
		if ensureErr != nil {
			return nil, ensureErr
		}
	}

	logPath := strings.TrimSpace(opts.LogPath)
	if logPath == "" {
		logPath = filepath.Join(config.Dir(), "cloudflared.log")
	}
	if err := os.MkdirAll(filepath.Dir(logPath), 0o700); err != nil {
		return nil, err
	}

	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = 45 * time.Second
	}

	args := []string{"tunnel", "--url", "http://127.0.0.1:" + itoa(opts.Port), "--no-autoupdate"}
	if protocol != "" {
		args = append(args, "--protocol", protocol)
	}
	cmd := exec.Command(binInfo.Path, args...)
	cmd.Env = applyProxyEnv(os.Environ(), proxyURL)
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	cmd.Stderr = cmd.Stdout
	if err := cmd.Start(); err != nil {
		return nil, &config.Error{Msg: fmt.Sprintf("failed to start cloudflared (%s): %v", binInfo.Path, err)}
	}

	type quickEvent struct {
		url     string
		lastErr string
		exited  bool
		exitErr error
	}

	events := make(chan quickEvent, 16)
	readDone := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		defer close(readDone)
		logFile, _ := os.OpenFile(logPath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
		defer func() {
			if logFile != nil {
				_ = logFile.Close()
			}
		}()
		sent := false
		sc := bufio.NewScanner(stdout)
		sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
		for sc.Scan() {
			line := sc.Text()
			if logFile != nil {
				_, _ = logFile.WriteString(line + "\n")
			}
			if !sent {
				if url := TryCloudflareURL(line); url != "" {
					events <- quickEvent{url: url}
					sent = true
					continue
				}
			}
			if isTunnelErrorLine(line) {
				select {
				case events <- quickEvent{lastErr: sanitizeLogLine(line, "")}:
				default:
				}
			}
		}
	}()
	go func() {
		<-readDone
		waitErr := cmd.Wait()
		done <- waitErr
		close(done)
		select {
		case events <- quickEvent{exited: true, exitErr: waitErr}:
		default:
		}
	}()

	handle := &Handle{
		TargetPort: opts.Port,
		cmd:        cmd,
		done:       done,
		Binary:     binInfo,
	}

	effectiveProxy := proxyURL
	if effectiveProxy == "" {
		effectiveProxy, _ = ResolveEnvProxy()
	}
	if protocol == "quic" && isHTTPProxyURL(effectiveProxy) {
		handle.Warning = "protocol=quic typically does not traverse HTTP/HTTPS proxies; consider --protocol http2 if connection fails"
	}

	timer := time.NewTimer(timeout)
	defer timer.Stop()

	lastErr := ""
	for {
		select {
		case <-ctx.Done():
			handle.Close()
			return nil, ctx.Err()
		case <-timer.C:
			handle.Close()
			if lastErr != "" {
				return nil, &config.Error{Msg: i18n.T("err.tunnel_timeout", nil) + " (" + lastErr + ")"}
			}
			return nil, &config.Error{Msg: i18n.T("err.tunnel_timeout", nil)}
		case ev := <-events:
			if ev.lastErr != "" {
				lastErr = ev.lastErr
			}
			if ev.url != "" {
				handle.URL = ev.url
				return handle, nil
			}
			if ev.exited {
				handle.Close()
				if lastErr != "" {
					return nil, &config.Error{Msg: fmt.Sprintf("%s (%s)", i18n.T("err.no_trycloudflare", nil), lastErr)}
				}
				return nil, &config.Error{Msg: i18n.T("err.no_trycloudflare", nil)}
			}
		}
	}
}

// CheckExactPort verifies that host:port is not occupied by another process before binding a Named Tunnel.
func CheckExactPort(host string, port int) error {
	if pid := instance.ListenerPID(port); pid != 0 && pid != os.Getpid() && instance.IsOurs(pid) {
		return &instance.AlreadyRunning{Live: instance.Live{PID: pid, ListenHost: host, ListenPort: port, MCPURLs: []string{"http://127.0.0.1:" + itoa(port) + "/mcp"}}}
	}
	ln, err := net.Listen("tcp", host+":"+itoa(port))
	if err != nil {
		return &config.Error{
			Msg: i18n.T("err.named_port_busy", map[string]any{"host": host, "port": port}),
		}
	}
	_ = ln.Close()
	return nil
}

// PrepareOptions provides runtime overrides for PrepareWithOptions.
type PrepareOptions struct {
	CFToken  string
	Protocol string
	ProxyURL string
}

// ResolveCloudflareEffective merges runtime flags, env vars, and ~/.gemini-hands/cloudflare.json.
func ResolveCloudflareEffective(opts PrepareOptions) (CloudflareSettings, error) {
	settings, err := LoadCloudflareSettings()
	if err != nil && !errors.Is(err, ErrSettingsNotFound) {
		return CloudflareSettings{}, err
	}

	token := strings.TrimSpace(opts.CFToken)
	if token == "" {
		token = strings.TrimSpace(os.Getenv("CLOUDFLARE_TUNNEL_TOKEN"))
	}
	if token == "" {
		token = settings.Token
	}

	protocol := strings.TrimSpace(opts.Protocol)
	if protocol == "" {
		protocol = strings.TrimSpace(os.Getenv("GEMINI_HANDS_TUNNEL_PROTOCOL"))
	}
	if protocol == "" {
		protocol = settings.Protocol
	}
	normProto, err := NormalizeProtocol(protocol)
	if err != nil {
		return CloudflareSettings{}, err
	}

	proxyURL := strings.TrimSpace(opts.ProxyURL)
	if proxyURL == "" {
		proxyURL = strings.TrimSpace(os.Getenv("GEMINI_HANDS_TUNNEL_PROXY"))
	}
	if proxyURL == "" {
		proxyURL = settings.Proxy
	}
	normProxy, err := NormalizeProxyURL(proxyURL)
	if err != nil {
		return CloudflareSettings{}, err
	}

	out := settings
	out.Token = token
	if token != "" {
		info, parseErr := ParseCloudflareToken(token)
		if parseErr != nil {
			return CloudflareSettings{}, parseErr
		}
		out.Token = info.Token
		out.TunnelID = info.TunnelID
		out.AccountTag = info.AccountTag
	}
	out.Protocol = normProto
	out.Proxy = normProxy
	return out, nil
}

// Prepare checks tools and opens a tunnel or funnel. The caller listens on the returned port.
func Prepare(cfg config.Config) (config.Config, *Handle, error) {
	return PrepareWithOptions(cfg, PrepareOptions{})
}

// PrepareWithOptions checks tools and opens a tunnel or funnel with optional Cloudflare overrides.
func PrepareWithOptions(cfg config.Config, opts PrepareOptions) (config.Config, *Handle, error) {
	if err := RequireTools(cfg); err != nil {
		return cfg, nil, err
	}
	if live := instance.Find(&cfg); live != nil && live.PID != os.Getpid() {
		return cfg, nil, &instance.AlreadyRunning{Live: *live}
	}

	if cfg.Connect == "cloudflare" {
		effective, err := ResolveCloudflareEffective(opts)
		if err != nil {
			return cfg, nil, err
		}
		if effective.Token != "" {
			prefDomain := ""
			if Named(cfg.PublicBaseURL) {
				prefDomain = cfg.PublicBaseURL
			}
			opened, err := StartNamedTunnel(context.Background(), NamedTunnelOptions{
				Token:           effective.Token,
				PreferredDomain: prefDomain,
				PreferredPort:   cfg.ListenPort,
				Protocol:        effective.Protocol,
				ProxyURL:        effective.Proxy,
				StatusOut:       os.Stdout,
			})
			if err != nil {
				return cfg, nil, err
			}
			finalPort := cfg.ListenPort
			if finalPort == config.DefaultPort && opened.TargetPort > 0 {
				finalPort = opened.TargetPort
			} else if finalPort == 0 {
				if opened.TargetPort > 0 {
					finalPort = opened.TargetPort
				} else {
					finalPort = config.DefaultPort
				}
			}
			if err := CheckExactPort(listenHost(cfg), finalPort); err != nil {
				opened.Close()
				return cfg, nil, err
			}
			normalized, err := normalize(opened.URL)
			if err != nil {
				opened.Close()
				return cfg, nil, err
			}
			cfg.ListenPort = finalPort
			cfg.PublicBaseURL = normalized
			if _, err := config.Write(cfg); err != nil {
				opened.Close()
				return cfg, nil, err
			}
			return cfg, opened, nil
		}

		port, holder, err := claimPort(listenHost(cfg), cfg.ListenPort)
		if err != nil {
			return cfg, nil, err
		}
		if port != cfg.ListenPort {
			announcePortShift(cfg, holder, port)
			cfg.ListenPort = port
		}
		var handle *Handle
		if NeedsAutoTunnel(cfg) {
			opened, err := StartQuickTunnelWithOptions(context.Background(), QuickTunnelOptions{
				Port:      cfg.ListenPort,
				Protocol:  effective.Protocol,
				ProxyURL:  effective.Proxy,
				StatusOut: os.Stdout,
			})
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
		}
		if _, err := config.Write(cfg); err != nil {
			if handle != nil {
				handle.Close()
			}
			return cfg, nil, err
		}
		return cfg, handle, nil
	}

	port, holder, err := claimPort(listenHost(cfg), cfg.ListenPort)
	if err != nil {
		return cfg, nil, err
	}
	if port != cfg.ListenPort {
		announcePortShift(cfg, holder, port)
		cfg.ListenPort = port
	}
	if NeedsFunnel(cfg) {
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
		return cfg, nil, err
	}
	return cfg, nil, nil
}

func announcePortShift(cfg config.Config, holder string, port int) {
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
