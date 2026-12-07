package tunnel

import "testing"

func TestNamedTunnelAndURLParsing(t *testing.T) {
	if Named("https://xxxx.trycloudflare.com") || Named("https://www.cloudflare.com") || Named("") {
		t.Fatal("those are not named tunnels")
	}
	if !Named("https://space.example.com") {
		t.Fatal("named host")
	}
	if got := TryCloudflareURL("see https://abc-def.trycloudflare.com/path and terms"); got != "https://abc-def.trycloudflare.com" {
		t.Fatalf("url %s", got)
	}
	if got := TryCloudflareURL("POST https://api.trycloudflare.com/tunnel failed"); got != "" {
		t.Fatalf("api host should be ignored, got %q", got)
	}
	if got := TryCloudflareURL("contacted https://api.trycloudflare.com then assigned https://My-Demo.trycloudflare.com"); got != "https://my-demo.trycloudflare.com" {
		t.Fatalf("expected my-demo host, got %q", got)
	}
	if got := FunnelURLFromText("https://machine.example.ts.net ready"); got != "https://machine.example.ts.net" {
		t.Fatalf("funnel %s", got)
	}
	status := map[string]any{"Web": map[string]any{"machine.example.ts.net:443": map[string]any{}}}
	if got := FunnelURLFromStatus(status); got != "https://machine.example.ts.net" {
		t.Fatalf("status %s", got)
	}
}
