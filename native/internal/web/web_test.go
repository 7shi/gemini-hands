package web

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/luckfu/gemini-hands/native/internal/runtime"
)

func TestLoginCookieAndThrottle(t *testing.T) {
	rt := runtime.New(1000, t.TempDir())
	gate := NewGate("owner-password-ok", rt, true)
	mux := http.NewServeMux()
	gate.Routes(mux)
	ts := httptest.NewServer(mux)
	defer ts.Close()
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	ok, err := client.Post(ts.URL+"/web/login", "application/x-www-form-urlencoded", strings.NewReader("owner_token=owner-password-ok"))
	if err != nil {
		t.Fatal(err)
	}
	defer ok.Body.Close()
	if ok.StatusCode != http.StatusSeeOther {
		t.Fatalf("login status %d", ok.StatusCode)
	}
	cookie := ok.Header.Get("Set-Cookie")
	if !strings.Contains(cookie, "Secure") || !strings.Contains(cookie, "HttpOnly") {
		t.Fatalf("cookie %s", cookie)
	}
	for i := 0; i < 10; i++ {
		bad, err := http.NewRequest(http.MethodPost, ts.URL+"/web/login", strings.NewReader("owner_token=wrong"))
		if err != nil {
			t.Fatal(err)
		}
		bad.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		bad.Header.Set("CF-Connecting-IP", "203.0.113.10")
		resp, err := client.Do(bad)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("attempt %d status %d", i, resp.StatusCode)
		}
	}
	throttled, err := http.NewRequest(http.MethodPost, ts.URL+"/web/login", strings.NewReader("owner_token=owner-password-ok"))
	if err != nil {
		t.Fatal(err)
	}
	throttled.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	throttled.Header.Set("CF-Connecting-IP", "203.0.113.10")
	resp, err := client.Do(throttled)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("throttle status %d", resp.StatusCode)
	}
	png, err := http.Get(ts.URL + "/icon.png")
	if err != nil {
		t.Fatal(err)
	}
	defer png.Body.Close()
	if png.StatusCode != 200 || !strings.Contains(png.Header.Get("Content-Type"), "image/png") {
		t.Fatalf("icon %d %s", png.StatusCode, png.Header.Get("Content-Type"))
	}
}

func TestPNGIs512(t *testing.T) {
	data := PNG()
	if len(data) < 24 || string(data[:8]) != "\x89PNG\r\n\x1a\n" {
		t.Fatal("not a png")
	}
	width := int(data[16])<<24 | int(data[17])<<16 | int(data[18])<<8 | int(data[19])
	height := int(data[20])<<24 | int(data[21])<<16 | int(data[22])<<8 | int(data[23])
	if width != 512 || height != 512 {
		t.Fatalf("size %dx%d", width, height)
	}
}
