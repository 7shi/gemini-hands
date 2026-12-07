package tunnel

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/luckfu/gemini-hands/native/internal/config"
)

// ErrSettingsNotFound means cloudflare.json does not exist yet.
var ErrSettingsNotFound = errors.New("cloudflare settings not found")

// TokenInfo describes a decoded Cloudflare Tunnel token without exposing its secret.
type TokenInfo struct {
	Token      string
	AccountTag string
	TunnelID   string
}

// CloudflareSettings stores secret/advanced Cloudflare Tunnel settings in ~/.gemini-hands/cloudflare.json (0600),
// keeping secrets separate from config.json.
type CloudflareSettings struct {
	Token       string `json:"token,omitempty"`
	TunnelID    string `json:"tunnelId,omitempty"`
	AccountTag  string `json:"accountTag,omitempty"`
	Protocol    string `json:"protocol,omitempty"`
	Proxy       string `json:"proxy,omitempty"`
	BearerToken string `json:"bearerToken,omitempty"`
	UpdatedAt   string `json:"updatedAt,omitempty"`
}

// IsEmpty reports whether no Cloudflare settings are configured.
func (s CloudflareSettings) IsEmpty() bool {
	return strings.TrimSpace(s.Token) == "" &&
		strings.TrimSpace(s.Protocol) == "" &&
		strings.TrimSpace(s.Proxy) == "" &&
		strings.TrimSpace(s.BearerToken) == ""
}

type cfTokenPayload struct {
	A string `json:"a"`
	T string `json:"t"`
	S string `json:"s"`
}

// CloudflareSettingsPath returns ~/.gemini-hands/cloudflare.json.
func CloudflareSettingsPath() string {
	return filepath.Join(config.Dir(), "cloudflare.json")
}

// ParseCloudflareToken extracts and validates a Cloudflare Tunnel token.
// Accepts raw base64 tokens as well as pasted `cloudflared service install <tok>`,
// `cloudflared tunnel run --token <tok>`, or `TUNNEL_TOKEN=<tok>` snippets.
func ParseCloudflareToken(raw string) (TokenInfo, error) {
	trimmed := strings.TrimSpace(raw)
	trimmed = strings.Trim(trimmed, `"'`)
	if trimmed == "" {
		return TokenInfo{}, &config.Error{Msg: "Cloudflare tunnel token is empty"}
	}

	candidates := collectTokenCandidates(trimmed)
	for _, cand := range candidates {
		if info, ok := decodeCFToken(cand); ok {
			return info, nil
		}
	}
	return TokenInfo{}, &config.Error{
		Msg: "invalid Cloudflare tunnel token (expected base64 JSON containing account tag, tunnel ID, and secret)",
	}
}

func collectTokenCandidates(trimmed string) []string {
	var candidates []string
	add := func(s string) {
		s = strings.TrimSpace(strings.Trim(s, `"'`))
		if s != "" {
			candidates = append(candidates, s)
		}
	}

	fields := strings.Fields(trimmed)
	for i, field := range fields {
		clean := strings.Trim(field, `"'`)
		if strings.HasPrefix(clean, "TUNNEL_TOKEN=") {
			add(strings.TrimPrefix(clean, "TUNNEL_TOKEN="))
		} else if strings.HasPrefix(clean, "--token=") {
			add(strings.TrimPrefix(clean, "--token="))
		} else if (clean == "--token" || clean == "-t" || clean == "install") && i+1 < len(fields) {
			add(fields[i+1])
		}
	}
	if len(fields) == 1 {
		add(fields[0])
	} else {
		for _, field := range fields {
			add(field)
		}
	}
	return candidates
}

func decodeCFToken(tok string) (TokenInfo, bool) {
	if strings.ContainsAny(tok, " \t\r\n") || len(tok) < 16 {
		return TokenInfo{}, false
	}
	encodings := []*base64.Encoding{
		base64.StdEncoding,
		base64.RawStdEncoding,
		base64.URLEncoding,
		base64.RawURLEncoding,
	}
	for _, enc := range encodings {
		decoded, err := enc.DecodeString(tok)
		if err != nil {
			continue
		}
		var payload cfTokenPayload
		if err := json.Unmarshal(decoded, &payload); err != nil {
			continue
		}
		if strings.TrimSpace(payload.A) == "" || strings.TrimSpace(payload.T) == "" || strings.TrimSpace(payload.S) == "" {
			continue
		}
		return TokenInfo{
			Token:      tok,
			AccountTag: strings.TrimSpace(payload.A),
			TunnelID:   strings.TrimSpace(payload.T),
		}, true
	}
	return TokenInfo{}, false
}

// MaskSecret obscures a secret for display, keeping only prefix/suffix when long enough.
func MaskSecret(s string) string {
	s = strings.TrimSpace(s)
	if len(s) < 14 {
		return "****"
	}
	return s[:6] + "..." + s[len(s)-4:]
}

// GenerateBearerToken returns a random static Bearer token prefixed with gh_.
func GenerateBearerToken() (string, error) {
	buf := make([]byte, 32)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("generate bearer token: %w", err)
	}
	return "gh_" + base64.RawURLEncoding.EncodeToString(buf), nil
}

// LoadCloudflareSettings reads and validates cloudflare.json. Missing files return ErrSettingsNotFound.
func LoadCloudflareSettings() (CloudflareSettings, error) {
	path := CloudflareSettingsPath()
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return CloudflareSettings{}, ErrSettingsNotFound
		}
		return CloudflareSettings{}, &config.Error{Msg: fmt.Sprintf("cannot read %s: %v", path, err)}
	}
	var s CloudflareSettings
	if err := json.Unmarshal(data, &s); err != nil {
		return CloudflareSettings{}, &config.Error{Msg: fmt.Sprintf("cloudflare settings file is not valid JSON: %s", path)}
	}
	if strings.TrimSpace(s.Token) != "" {
		info, err := ParseCloudflareToken(s.Token)
		if err != nil {
			return CloudflareSettings{}, err
		}
		s.Token = info.Token
		if s.TunnelID == "" {
			s.TunnelID = info.TunnelID
		}
		if s.AccountTag == "" {
			s.AccountTag = info.AccountTag
		}
	} else {
		s.TunnelID = ""
		s.AccountTag = ""
	}
	normProto, err := NormalizeProtocol(s.Protocol)
	if err != nil {
		return CloudflareSettings{}, err
	}
	s.Protocol = normProto
	normProxy, err := NormalizeProxyURL(s.Proxy)
	if err != nil {
		return CloudflareSettings{}, err
	}
	s.Proxy = normProxy
	s.BearerToken = strings.TrimSpace(s.BearerToken)
	return s, nil
}

// SaveCloudflareSettings validates and writes cloudflare.json with mode 0600.
// If all fields are empty, any existing cloudflare.json is removed instead.
func SaveCloudflareSettings(s CloudflareSettings) (string, error) {
	if strings.TrimSpace(s.Token) != "" {
		info, err := ParseCloudflareToken(s.Token)
		if err != nil {
			return "", err
		}
		s.Token = info.Token
		s.TunnelID = info.TunnelID
		s.AccountTag = info.AccountTag
	} else {
		s.Token = ""
		s.TunnelID = ""
		s.AccountTag = ""
	}
	normProto, err := NormalizeProtocol(s.Protocol)
	if err != nil {
		return "", err
	}
	s.Protocol = normProto
	normProxy, err := NormalizeProxyURL(s.Proxy)
	if err != nil {
		return "", err
	}
	s.Proxy = normProxy
	s.BearerToken = strings.TrimSpace(s.BearerToken)

	path := CloudflareSettingsPath()
	if s.IsEmpty() {
		if _, err := DeleteCloudflareSettings(); err != nil {
			return "", err
		}
		return path, nil
	}

	s.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	if err := os.MkdirAll(config.Dir(), 0o700); err != nil {
		return "", err
	}
	raw, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return "", err
	}
	raw = append(raw, '\n')
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return "", err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return "", err
	}
	return path, nil
}

// DeleteCloudflareSettings removes cloudflare.json if present.
func DeleteCloudflareSettings() (bool, error) {
	path := CloudflareSettingsPath()
	err := os.Remove(path)
	if err == nil {
		return true, nil
	}
	if os.IsNotExist(err) {
		return false, nil
	}
	return false, err
}

// NormalizePublicDomain normalizes a user-supplied https domain (accepting bare hosts or https://host/mcp).
func NormalizePublicDomain(raw string) (string, error) {
	text := strings.TrimSpace(raw)
	if text == "" {
		return "", nil
	}
	if !strings.Contains(text, "://") {
		text = "https://" + text
	}
	norm, err := normalize(text)
	if err != nil {
		return "", err
	}
	if !strings.HasPrefix(norm, "https://") {
		return "", &config.Error{Msg: "tunnel domain must use https://"}
	}
	return norm, nil
}

// NormalizeProtocol validates a cloudflared transport protocol ("", "auto", "http2", "quic").
func NormalizeProtocol(raw string) (string, error) {
	p := strings.ToLower(strings.TrimSpace(raw))
	switch p {
	case "", "auto", "http2", "quic":
		return p, nil
	default:
		return "", &config.Error{
			Msg: fmt.Sprintf("tunnel protocol must be auto, http2, or quic (got %q)", raw),
		}
	}
}

// NormalizeProxyURL validates an outbound proxy URL (http, https, socks5, socks5h).
func NormalizeProxyURL(raw string) (string, error) {
	text := strings.TrimSpace(raw)
	if text == "" {
		return "", nil
	}
	parsed, err := url.Parse(text)
	if err != nil || parsed.Host == "" {
		return "", &config.Error{
			Msg: fmt.Sprintf("invalid proxy URL %q (expected e.g. http://127.0.0.1:7890 or socks5://127.0.0.1:1080)", raw),
		}
	}
	scheme := strings.ToLower(parsed.Scheme)
	switch scheme {
	case "http", "https", "socks5", "socks5h":
	default:
		return "", &config.Error{
			Msg: fmt.Sprintf("unsupported proxy scheme %q (expected http, https, socks5, or socks5h)", parsed.Scheme),
		}
	}
	parsed.Scheme = scheme
	return parsed.String(), nil
}

// MaskProxyURL redacts any password in proxy userinfo before printing.
func MaskProxyURL(raw string) string {
	text := strings.TrimSpace(raw)
	if text == "" {
		return ""
	}
	parsed, err := url.Parse(text)
	if err != nil || parsed.User == nil {
		return text
	}
	user := parsed.User.Username()
	if _, hasPass := parsed.User.Password(); hasPass {
		hostPort := parsed.Host
		path := parsed.RequestURI()
		if path == "/" {
			path = ""
		}
		return parsed.Scheme + "://" + user + ":***@" + hostPort + path
	}
	return parsed.String()
}

// ResolveEnvProxy returns the first configured outbound proxy URL and its env var name.
func ResolveEnvProxy() (urlStr string, envName string) {
	for _, name := range []string{
		"GEMINI_HANDS_TUNNEL_PROXY",
		"HTTPS_PROXY",
		"https_proxy",
		"ALL_PROXY",
		"all_proxy",
		"HTTP_PROXY",
		"http_proxy",
	} {
		if val := strings.TrimSpace(os.Getenv(name)); val != "" {
			return val, name
		}
	}
	return "", ""
}
