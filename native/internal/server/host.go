package server

import (
	"net"
	"net/http"
	"net/url"
	"strings"
)

// publicHostAllowed reports whether hostHeader is the configured public origin.
// The hostname must match exactly. The port may be omitted, the URL's explicit
// port, or the scheme default (443 for https, 80 for http). A different port,
// a suffix, or a prefix is not this host.
func publicHostAllowed(hostHeader, publicBase string) bool {
	if strings.TrimSpace(publicBase) == "" || strings.TrimSpace(hostHeader) == "" {
		return false
	}
	parsed, err := url.Parse(publicBase)
	if err != nil {
		return false
	}
	name := parsed.Hostname()
	if name == "" || strings.ContainsAny(hostHeader, " \t") {
		return false
	}
	host, port, err := splitHost(hostHeader)
	if err != nil || !strings.EqualFold(host, name) {
		return false
	}
	if port == "" {
		return true
	}
	if parsed.Port() != "" && port == parsed.Port() {
		return true
	}
	switch strings.ToLower(parsed.Scheme) {
	case "https":
		return port == "443"
	case "http":
		return port == "80"
	default:
		return false
	}
}

func splitHost(hostport string) (string, string, error) {
	host, port, err := net.SplitHostPort(hostport)
	if err != nil {
		if strings.Contains(hostport, ":") {
			return "", "", err
		}
		return strings.Trim(hostport, "[]"), "", nil
	}
	return strings.Trim(host, "[]"), port, nil
}

func loopbackRequest(r *http.Request) bool {
	local, ok := r.Context().Value(http.LocalAddrContextKey).(net.Addr)
	if !ok || local == nil {
		return false
	}
	return hostIsLoopback(local.String())
}

func hostIsLoopback(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		host = strings.Trim(addr, "[]")
	}
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}
