package tunnel

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestParseRemoteConfigAndResolveIngress(t *testing.T) {
	textLine := `2026-12-04T09:00:00Z INF Updated to new configuration config="{\"ingress\":[{\"hostname\":\"mcp.example.com\",\"service\":\"http://127.0.0.1:7676\"},{\"service\":\"http_status:404\"}]}" version=1`
	rules, ok := ParseRemoteConfigLine(textLine)
	if !ok || len(rules) != 2 {
		t.Fatalf("ParseRemoteConfigLine(text) failed: ok=%v rules=%+v", ok, rules)
	}
	if rules[0].Hostname != "mcp.example.com" || rules[0].Service != "http://127.0.0.1:7676" {
		t.Fatalf("unexpected rule 0: %+v", rules[0])
	}

	jsonLine := `{"level":"info","config":{"ingress":[{"hostname":"alt.example.com","service":"http://localhost:8888"},{"service":"http_status:404"}]},"message":"Updated to new configuration"}`
	jRules, ok := ParseRemoteConfigLine(jsonLine)
	if !ok || len(jRules) != 2 || jRules[0].Hostname != "alt.example.com" {
		t.Fatalf("ParseRemoteConfigLine(json) failed: ok=%v rules=%+v", ok, jRules)
	}

	if p := ExtractLocalPort("http://127.0.0.1:7676"); p != 7676 {
		t.Fatalf("expected 7676, got %d", p)
	}
	if p := ExtractLocalPort("http://[::1]:9000/mcp"); p != 9000 {
		t.Fatalf("expected 9000, got %d", p)
	}
	if p := ExtractLocalPort("http_status:404"); p != 0 {
		t.Fatalf("expected 0 for catch-all, got %d", p)
	}

	// Single rule auto-detect
	u, port, warn, err := ResolveNamedIngress(rules, "", 0)
	if err != nil || u != "https://mcp.example.com" || port != 7676 || warn != "" {
		t.Fatalf("ResolveNamedIngress single failed: url=%s port=%d warn=%q err=%v", u, port, warn, err)
	}

	// Port mismatch warning
	_, _, warn, err = ResolveNamedIngress(rules, "https://mcp.example.com", 9999)
	if err != nil || warn == "" {
		t.Fatalf("expected warning on port mismatch, got warn=%q err=%v", warn, err)
	}

	// Multi-rule ambiguity without domain or matching port
	multi := []IngressRule{
		{Hostname: "a.example.com", Service: "http://127.0.0.1:7001"},
		{Hostname: "b.example.com", Service: "http://127.0.0.1:7002"},
	}
	if _, _, _, err := ResolveNamedIngress(multi, "", 0); err == nil {
		t.Fatal("expected ambiguity error for multi-rule without domain")
	}
	// Multi-rule disambiguated by preferredPort
	u, port, _, err = ResolveNamedIngress(multi, "", 7002)
	if err != nil || u != "https://b.example.com" || port != 7002 {
		t.Fatalf("expected b.example.com on 7002, got url=%s port=%d err=%v", u, port, err)
	}

	// No hostname rules
	if _, _, _, err := ResolveNamedIngress([]IngressRule{{Service: "http_status:404"}}, "", 0); err == nil {
		t.Fatal("expected error when only catch-all exists")
	}
}

func TestStartNamedTunnelFakeBinary(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script fake binary test runs on unix")
	}
	home := t.TempDir()
	t.Setenv("GEMINI_HANDS_HOME", home)
	t.Setenv("GEMINI_SPACE_HOME", "")

	tok := makeTestCFToken(t, "acc-live", "tun-live", "sec-live")
	argsLog := filepath.Join(home, "argv.txt")
	envLog := filepath.Join(home, "env.txt")
	fakeBin := filepath.Join(home, "fake-cloudflared")

	script := `#!/bin/sh
printf '%s\n' "$*" > "` + argsLog + `"
printf '%s' "$TUNNEL_TOKEN" > "` + envLog + `"
echo '2026-12-04T09:00:00Z INF Registered tunnel connection connIndex=0'
echo '2026-12-04T09:00:00Z INF Updated to new configuration config="{\"ingress\":[{\"hostname\":\"mcp.demo.dev\",\"service\":\"http://127.0.0.1:7766\"},{\"service\":\"http_status:404\"}]}" version=1'
# Emit >128KB after readiness to verify continuous stdout draining without pipe deadlock
i=0
while [ $i -lt 1500 ]; do
  echo "2026-12-04T09:00:01Z DBG steady heartbeat line padding padding padding padding padding padding $i"
  i=$((i + 1))
done
trap 'exit 0' INT TERM
while true; do
  sleep 0.1
done
`
	if err := os.WriteFile(fakeBin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	handle, err := StartNamedTunnel(ctx, NamedTunnelOptions{
		Token:   tok,
		Binary:  fakeBin,
		Timeout: 10 * time.Second,
	})
	if err != nil {
		t.Fatalf("StartNamedTunnel failed: %v", err)
	}
	defer handle.Close()

	if handle.URL != "https://mcp.demo.dev" || handle.TargetPort != 7766 {
		t.Fatalf("unexpected handle result: url=%s port=%d", handle.URL, handle.TargetPort)
	}

	argvData, err := os.ReadFile(argsLog)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(argvData), tok) || strings.Contains(string(argvData), "--token") {
		t.Fatalf("token leaked onto command line args: %s", argvData)
	}

	envData, err := os.ReadFile(envLog)
	if err != nil {
		t.Fatal(err)
	}
	if string(envData) != tok {
		t.Fatalf("expected TUNNEL_TOKEN in env, got %q", envData)
	}

	handle.Close()
	select {
	case <-handle.Done():
	case <-time.After(6 * time.Second):
		t.Fatal("handle.Done() did not close after Close()")
	}
}

func TestStartNamedTunnelProtocolAndProxyEnv(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script fake binary test runs on unix")
	}
	home := t.TempDir()
	t.Setenv("GEMINI_HANDS_HOME", home)
	t.Setenv("GEMINI_SPACE_HOME", "")

	tok := makeTestCFToken(t, "acc-net", "tun-net", "sec-net")
	argsLog := filepath.Join(home, "argv.txt")
	envLog := filepath.Join(home, "proxy-env.txt")
	fakeBin := filepath.Join(home, "fake-cloudflared")

	script := `#!/bin/sh
printf '%s\n' "$*" > "` + argsLog + `"
printf 'HTTPS_PROXY=%s\nHTTP_PROXY=%s\nALL_PROXY=%s\nNO_PROXY=%s\nno_proxy=%s\n' \
  "$HTTPS_PROXY" "$HTTP_PROXY" "$ALL_PROXY" "$NO_PROXY" "$no_proxy" > "` + envLog + `"
echo '2026-12-04T09:00:00Z INF Registered tunnel connection connIndex=0'
echo '2026-12-04T09:00:00Z INF Updated to new configuration config="{\"ingress\":[{\"hostname\":\"mcp.net.dev\",\"service\":\"http://127.0.0.1:7676\"},{\"service\":\"http_status:404\"}]}" version=1'
trap 'exit 0' INT TERM
while true; do
  sleep 0.1
done
`
	if err := os.WriteFile(fakeBin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	t.Setenv("NO_PROXY", "corp.internal")
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	handle, err := StartNamedTunnel(ctx, NamedTunnelOptions{
		Token:    tok,
		Binary:   fakeBin,
		Protocol: "http2",
		ProxyURL: "http://127.0.0.1:7890",
		Timeout:  10 * time.Second,
	})
	if err != nil {
		t.Fatalf("StartNamedTunnel with protocol/proxy failed: %v", err)
	}
	defer handle.Close()

	argvData, err := os.ReadFile(argsLog)
	if err != nil {
		t.Fatal(err)
	}
	gotArgs := strings.TrimSpace(string(argvData))
	if gotArgs != "tunnel --no-autoupdate --protocol http2 run" {
		t.Fatalf("unexpected cloudflared args: %q", gotArgs)
	}

	envData, err := os.ReadFile(envLog)
	if err != nil {
		t.Fatal(err)
	}
	envText := string(envData)
	for _, want := range []string{
		"HTTPS_PROXY=http://127.0.0.1:7890",
		"HTTP_PROXY=http://127.0.0.1:7890",
		"ALL_PROXY=http://127.0.0.1:7890",
		"corp.internal",
		"127.0.0.1",
		"localhost",
		"::1",
	} {
		if !strings.Contains(envText, want) {
			t.Fatalf("missing %q in proxy env:\n%s", want, envText)
		}
	}
}

func TestApplyProxyEnvPreservesExistingAndAddsLoopbackBypass(t *testing.T) {
	base := []string{"HTTPS_PROXY=http://corp.proxy:8080", "NO_PROXY=10.0.0.0/8,Localhost"}
	got := applyProxyEnv(base, "")
	noProxy := getEnvFromSlice(got, "NO_PROXY")
	noProxyLower := getEnvFromSlice(got, "no_proxy")
	if noProxy != noProxyLower {
		t.Fatalf("expected NO_PROXY and no_proxy to match: %q vs %q", noProxy, noProxyLower)
	}
	for _, want := range []string{"10.0.0.0/8", "Localhost", "127.0.0.1", "::1"} {
		if !strings.Contains(noProxy, want) {
			t.Fatalf("expected %q in merged NO_PROXY %q", want, noProxy)
		}
	}
	if strings.Count(strings.ToLower(noProxy), "localhost") != 1 {
		t.Fatalf("expected deduplicated localhost in NO_PROXY, got %q", noProxy)
	}
}

func TestStartQuickTunnelWithOptionsFakeBinary(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script fake binary test runs on unix")
	}
	home := t.TempDir()
	t.Setenv("GEMINI_HANDS_HOME", home)
	t.Setenv("GEMINI_SPACE_HOME", "")

	argsLog := filepath.Join(home, "quick-argv.txt")
	envLog := filepath.Join(home, "quick-env.txt")
	fakeBin := filepath.Join(home, "fake-cloudflared")

	script := `#!/bin/sh
printf '%s\n' "$*" > "` + argsLog + `"
printf 'HTTPS_PROXY=%s\nNO_PROXY=%s\n' "$HTTPS_PROXY" "$NO_PROXY" > "` + envLog + `"
echo '2026-12-04T10:00:00Z INF +--------------------------------------------------------------------------------------------+'
echo '2026-12-04T10:00:00Z INF |  https://demo-quick.trycloudflare.com                                                      |'
echo '2026-12-04T10:00:00Z INF +--------------------------------------------------------------------------------------------+'
i=0
while [ $i -lt 1500 ]; do
  echo "2026-12-04T10:00:01Z DBG quick tunnel steady log padding padding padding padding padding padding $i"
  i=$((i + 1))
done
trap 'exit 0' INT TERM
while true; do
  sleep 0.1
done
`
	if err := os.WriteFile(fakeBin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	handle, err := StartQuickTunnelWithOptions(ctx, QuickTunnelOptions{
		Port:     7676,
		Binary:   fakeBin,
		Protocol: "http2",
		ProxyURL: "http://127.0.0.1:7890",
		Timeout:  10 * time.Second,
	})
	if err != nil {
		t.Fatalf("StartQuickTunnelWithOptions failed: %v", err)
	}
	defer handle.Close()

	if handle.URL != "https://demo-quick.trycloudflare.com" || handle.TargetPort != 7676 {
		t.Fatalf("unexpected quick handle: url=%s port=%d", handle.URL, handle.TargetPort)
	}

	argvData, err := os.ReadFile(argsLog)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(string(argvData)); got != "tunnel --url http://127.0.0.1:7676 --no-autoupdate --protocol http2" {
		t.Fatalf("unexpected quick tunnel args: %q", got)
	}

	envData, err := os.ReadFile(envLog)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(envData), "HTTPS_PROXY=http://127.0.0.1:7890") || !strings.Contains(string(envData), "127.0.0.1") {
		t.Fatalf("unexpected quick tunnel proxy env:\n%s", envData)
	}

	handle.Close()
	select {
	case <-handle.Done():
	case <-time.After(6 * time.Second):
		t.Fatal("quick handle.Done() did not close after Close()")
	}
}
