package tunnel

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/luckfu/gemini-hands/native/internal/config"
)

// IngressRule represents a hostname/service mapping pushed by Cloudflare Zero Trust.
type IngressRule struct {
	Hostname string `json:"hostname"`
	Path     string `json:"path,omitempty"`
	Service  string `json:"service"`
}

// NamedTunnelOptions configures StartNamedTunnel.
type NamedTunnelOptions struct {
	Token           string
	Binary          string
	PreferredDomain string
	PreferredPort   int
	Protocol        string
	ProxyURL        string
	Timeout         time.Duration
	LogPath         string
	StatusOut       io.Writer
}

type remoteIngressConfig struct {
	Ingress []IngressRule `json:"ingress"`
}

// ParseRemoteConfigLine extracts ingress rules from a cloudflared log line containing remote configuration.
func ParseRemoteConfigLine(line string) ([]IngressRule, bool) {
	trimmed := strings.TrimSpace(line)
	if trimmed == "" {
		return nil, false
	}

	// JSON-formatted log line: {"config":{"ingress":[...]}} or {"config":"{...}"}
	if strings.HasPrefix(trimmed, "{") {
		var obj map[string]json.RawMessage
		if json.Unmarshal([]byte(trimmed), &obj) == nil {
			if cfgRaw, ok := obj["config"]; ok {
				if rules, ok := decodeConfigJSON(cfgRaw); ok {
					return rules, true
				}
			}
		}
	}

	// Text log line: ... config="{\"ingress\":[...]}" ...
	idx := strings.Index(line, `config="`)
	if idx < 0 {
		return nil, false
	}
	start := idx + len(`config="`) - 1
	end := scanQuotedEnd(line, start)
	if end <= start {
		return nil, false
	}
	unquoted, err := strconv.Unquote(line[start:end])
	if err != nil {
		return nil, false
	}
	var parsed remoteIngressConfig
	if json.Unmarshal([]byte(unquoted), &parsed) != nil {
		return nil, false
	}
	if len(parsed.Ingress) == 0 {
		return nil, false
	}
	return parsed.Ingress, true
}

func decodeConfigJSON(raw json.RawMessage) ([]IngressRule, bool) {
	var parsed remoteIngressConfig
	if json.Unmarshal(raw, &parsed) == nil && len(parsed.Ingress) > 0 {
		return parsed.Ingress, true
	}
	var asString string
	if json.Unmarshal(raw, &asString) == nil && strings.TrimSpace(asString) != "" {
		if json.Unmarshal([]byte(asString), &parsed) == nil && len(parsed.Ingress) > 0 {
			return parsed.Ingress, true
		}
	}
	return nil, false
}

func scanQuotedEnd(s string, openQuote int) int {
	escaped := false
	for i := openQuote + 1; i < len(s); i++ {
		if escaped {
			escaped = false
			continue
		}
		if s[i] == '\\' {
			escaped = true
			continue
		}
		if s[i] == '"' {
			return i + 1
		}
	}
	return -1
}

// ExtractLocalPort extracts the numeric port from a local http(s):// service target, or 0.
func ExtractLocalPort(service string) int {
	trimmed := strings.TrimSpace(service)
	if trimmed == "" {
		return 0
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return 0
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return 0
	}
	portStr := u.Port()
	if portStr == "" {
		return 0
	}
	n, err := strconv.Atoi(portStr)
	if err != nil || n < 1 || n > 65535 {
		return 0
	}
	return n
}

// ResolveNamedIngress chooses the public https URL and target local port from cloudflared ingress rules.
func ResolveNamedIngress(rules []IngressRule, preferredDomain string, preferredPort int) (publicURL string, targetPort int, warning string, err error) {
	var hostRules []IngressRule
	for _, r := range rules {
		if strings.TrimSpace(r.Hostname) != "" {
			hostRules = append(hostRules, r)
		}
	}

	if strings.TrimSpace(preferredDomain) != "" {
		norm, normErr := NormalizePublicDomain(preferredDomain)
		if normErr != nil {
			return "", 0, "", normErr
		}
		prefHost, _ := splitHost(norm)
		for _, r := range hostRules {
			if strings.EqualFold(strings.TrimSpace(r.Hostname), prefHost) {
				targetPort = ExtractLocalPort(r.Service)
				if preferredPort > 0 && targetPort > 0 && preferredPort != targetPort {
					warning = fmt.Sprintf(
						"Cloudflare ingress for %s points to port %d (%s), while local listen port is %d",
						prefHost, targetPort, r.Service, preferredPort,
					)
				}
				return norm, targetPort, warning, nil
			}
		}
		if len(hostRules) > 0 {
			var known []string
			for _, r := range hostRules {
				known = append(known, strings.TrimSpace(r.Hostname))
			}
			warning = fmt.Sprintf(
				"Domain %s was not found in tunnel ingress rules (%s); make sure Cloudflare DNS/Public Hostname points to this tunnel",
				prefHost, strings.Join(known, ", "),
			)
		}
		return norm, 0, warning, nil
	}

	if len(hostRules) == 0 {
		return "", 0, "", &config.Error{
			Msg: "Cloudflare tunnel connected, but no Public Hostname ingress rule was found; configure a Public Hostname in Cloudflare Zero Trust Dashboard or pass --domain https://<your-domain>",
		}
	}
	if len(hostRules) == 1 {
		rule := hostRules[0]
		norm, normErr := NormalizePublicDomain("https://" + strings.TrimSpace(rule.Hostname))
		if normErr != nil {
			return "", 0, "", normErr
		}
		targetPort = ExtractLocalPort(rule.Service)
		if preferredPort > 0 && targetPort > 0 && preferredPort != targetPort {
			warning = fmt.Sprintf(
				"Cloudflare ingress for %s points to port %d (%s), while local listen port is %d",
				strings.TrimSpace(rule.Hostname), targetPort, rule.Service, preferredPort,
			)
		}
		return norm, targetPort, warning, nil
	}

	if preferredPort > 0 {
		var matched []IngressRule
		for _, r := range hostRules {
			if ExtractLocalPort(r.Service) == preferredPort {
				matched = append(matched, r)
			}
		}
		if len(matched) == 1 {
			norm, normErr := NormalizePublicDomain("https://" + strings.TrimSpace(matched[0].Hostname))
			if normErr != nil {
				return "", 0, "", normErr
			}
			return norm, preferredPort, "", nil
		}
	}

	var hosts []string
	for _, r := range hostRules {
		hosts = append(hosts, fmt.Sprintf("https://%s -> %s", strings.TrimSpace(r.Hostname), strings.TrimSpace(r.Service)))
	}
	return "", 0, "", &config.Error{
		Msg: fmt.Sprintf("multiple Cloudflare Public Hostnames configured on this tunnel (%s); specify one with --domain https://<host>", strings.Join(hosts, ", ")),
	}
}

// StartNamedTunnel launches `cloudflared tunnel --no-autoupdate run` with TUNNEL_TOKEN via env,
// waits for registration and remote configuration, and keeps draining output to logPath.
func StartNamedTunnel(ctx context.Context, opts NamedTunnelOptions) (*Handle, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	info, err := ParseCloudflareToken(opts.Token)
	if err != nil {
		return nil, err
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

	args := []string{"tunnel", "--no-autoupdate"}
	if protocol != "" {
		args = append(args, "--protocol", protocol)
	}
	args = append(args, "run")

	cmd := exec.Command(binInfo.Path, args...)
	env := withEnv(os.Environ(), "TUNNEL_TOKEN", info.Token)
	env = applyProxyEnv(env, proxyURL)
	cmd.Env = env
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	cmd.Stderr = cmd.Stdout
	if err := cmd.Start(); err != nil {
		return nil, &config.Error{Msg: fmt.Sprintf("failed to start cloudflared (%s): %v", binInfo.Path, err)}
	}

	type readyEvent struct {
		connected bool
		rules     []IngressRule
		hasRules  bool
		lastErr   string
		exited    bool
		exitErr   error
	}

	events := make(chan readyEvent, 16)
	done := make(chan error, 1)
	readDone := make(chan struct{})

	go func() {
		defer close(readDone)
		logFile, _ := os.OpenFile(logPath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
		defer func() {
			if logFile != nil {
				_ = logFile.Close()
			}
		}()

		sc := bufio.NewScanner(stdout)
		sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
		for sc.Scan() {
			line := sc.Text()
			if logFile != nil {
				_, _ = logFile.WriteString(strings.ReplaceAll(line, info.Token, "[REDACTED]") + "\n")
			}
			var ev readyEvent
			var interesting bool
			if rules, ok := ParseRemoteConfigLine(line); ok {
				ev.rules = rules
				ev.hasRules = true
				interesting = true
			}
			if isTunnelConnectedLine(line) {
				ev.connected = true
				interesting = true
			}
			if isTunnelErrorLine(line) {
				ev.lastErr = sanitizeLogLine(line, info.Token)
				interesting = true
			}
			if interesting {
				select {
				case events <- ev:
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
		case events <- readyEvent{exited: true, exitErr: waitErr}:
		default:
		}
	}()

	handle := &Handle{
		cmd:    cmd,
		done:   done,
		Binary: binInfo,
	}

	var connected bool
	var rules []IngressRule
	var hasRules bool
	var lastErr string
	var graceTimer *time.Timer
	var graceCh <-chan time.Time
	defer func() {
		if graceTimer != nil {
			graceTimer.Stop()
		}
	}()

	timer := time.NewTimer(timeout)
	defer timer.Stop()

waitLoop:
	for {
		if connected && hasRules {
			break waitLoop
		}
		select {
		case <-ctx.Done():
			handle.Close()
			return nil, ctx.Err()
		case <-timer.C:
			handle.Close()
			detail := ""
			if lastErr != "" {
				detail = " (" + lastErr + ")"
			}
			return nil, &config.Error{
				Msg: fmt.Sprintf("timed out waiting for Cloudflare tunnel connection%s; see %s", detail, logPath),
			}
		case <-graceCh:
			break waitLoop
		case ev := <-events:
			if ev.connected {
				connected = true
				if strings.TrimSpace(opts.PreferredDomain) != "" && !hasRules && graceTimer == nil {
					graceTimer = time.NewTimer(3 * time.Second)
					graceCh = graceTimer.C
				}
			}
			if ev.hasRules {
				rules = ev.rules
				hasRules = true
			}
			if ev.lastErr != "" {
				lastErr = ev.lastErr
			}
			if ev.exited {
				handle.Close()
				detail := lastErr
				if detail == "" && ev.exitErr != nil {
					detail = ev.exitErr.Error()
				}
				if detail != "" {
					return nil, &config.Error{
						Msg: fmt.Sprintf("cloudflared exited before tunnel became ready: %s (see %s)", detail, logPath),
					}
				}
				return nil, &config.Error{
					Msg: fmt.Sprintf("cloudflared exited before tunnel became ready (see %s)", logPath),
				}
			}
		}
	}

	publicURL, targetPort, warning, resErr := ResolveNamedIngress(rules, opts.PreferredDomain, opts.PreferredPort)
	if resErr != nil {
		handle.Close()
		return nil, resErr
	}
	effectiveProxy := proxyURL
	if effectiveProxy == "" {
		effectiveProxy, _ = ResolveEnvProxy()
	}
	if protocol == "quic" && isHTTPProxyURL(effectiveProxy) {
		quicNote := "protocol=quic typically does not traverse HTTP/HTTPS proxies; consider --protocol http2 if connection fails"
		if warning != "" {
			warning += "; " + quicNote
		} else {
			warning = quicNote
		}
	}
	handle.URL = publicURL
	handle.TargetPort = targetPort
	handle.Warning = warning
	handle.Rules = rules
	return handle, nil
}

func isTunnelConnectedLine(line string) bool {
	lower := strings.ToLower(line)
	if strings.Contains(lower, "registered tunnel connection") {
		return true
	}
	return strings.Contains(lower, "connection ") && strings.Contains(lower, " registered")
}

func isTunnelErrorLine(line string) bool {
	lower := strings.ToLower(line)
	return strings.Contains(line, " ERR ") ||
		strings.Contains(lower, "unauthorized") ||
		strings.Contains(lower, "tunnel token is not valid") ||
		strings.Contains(lower, "failed to serve tunnel")
}

func sanitizeLogLine(line, secret string) string {
	cleaned := strings.TrimSpace(strings.ReplaceAll(line, secret, "[REDACTED]"))
	if len(cleaned) > 220 {
		return cleaned[:220] + "..."
	}
	return cleaned
}

func withEnv(base []string, key, val string) []string {
	prefix := key + "="
	out := make([]string, 0, len(base)+1)
	for _, entry := range base {
		if strings.HasPrefix(entry, prefix) {
			continue
		}
		out = append(out, entry)
	}
	out = append(out, prefix+val)
	return out
}

func getEnvFromSlice(env []string, key string) string {
	prefix := key + "="
	for _, entry := range env {
		if strings.HasPrefix(entry, prefix) {
			return strings.TrimPrefix(entry, prefix)
		}
	}
	return ""
}

func applyProxyEnv(base []string, explicitProxy string) []string {
	out := append([]string(nil), base...)
	proxy := strings.TrimSpace(explicitProxy)
	hasAnyProxy := proxy != ""
	if !hasAnyProxy {
		for _, k := range []string{"HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy", "ALL_PROXY", "all_proxy"} {
			if strings.TrimSpace(getEnvFromSlice(out, k)) != "" {
				hasAnyProxy = true
				break
			}
		}
	}
	if proxy != "" {
		for _, k := range []string{"HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy", "ALL_PROXY", "all_proxy"} {
			out = withEnv(out, k, proxy)
		}
	}
	if hasAnyProxy {
		merged := mergeNoProxy(getEnvFromSlice(out, "NO_PROXY"), getEnvFromSlice(out, "no_proxy"))
		out = withEnv(out, "NO_PROXY", merged)
		out = withEnv(out, "no_proxy", merged)
	}
	return out
}

func mergeNoProxy(upper, lower string) string {
	seen := map[string]struct{}{}
	var items []string
	add := func(raw string) {
		for _, part := range strings.Split(raw, ",") {
			item := strings.TrimSpace(part)
			if item == "" {
				continue
			}
			key := strings.ToLower(item)
			if _, ok := seen[key]; ok {
				continue
			}
			seen[key] = struct{}{}
			items = append(items, item)
		}
	}
	add(upper)
	add(lower)
	add("127.0.0.1,localhost,::1")
	return strings.Join(items, ",")
}

func isHTTPProxyURL(raw string) bool {
	lower := strings.ToLower(strings.TrimSpace(raw))
	return strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://")
}
