package server

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/luckfu/gemini-hands/native/internal/runtime"
)

func TestPublicHostAllowlistIsExact(t *testing.T) {
	const base = "https://space.example"
	allowed := []string{"space.example", "SPACE.EXAMPLE", "space.example:443"}
	rejected := []string{
		"evil.example",
		"space.example.evil",
		"notspace.example",
		"space.example:444",
		"space.example:7676",
		"space.example.",
		"",
		"space.example/mcp",
	}
	for _, host := range allowed {
		if !publicHostAllowed(host, base) {
			t.Fatalf("expected %q to match %s", host, base)
		}
	}
	for _, host := range rejected {
		if publicHostAllowed(host, base) {
			t.Fatalf("expected %q to be rejected", host)
		}
	}
	if !publicHostAllowed("space.example:8443", "https://space.example:8443") {
		t.Fatal("explicit public port should match")
	}
	if publicHostAllowed("space.example:443", "https://space.example:8443") == false {
		t.Fatal("https default port stays allowed when the URL has an explicit port")
	}
	if publicHostAllowed("space.example:8443", "https://space.example") {
		t.Fatal("a non-default port is not the configured host")
	}
	if publicHostAllowed("space.example", "") || publicHostAllowed("evil.example", "https://space.example") {
		t.Fatal("empty origin or a different name must not match")
	}
}

func TestMCPPublicHostPassesLoopbackProtection(t *testing.T) {
	home := t.TempDir()
	t.Setenv("GEMINI_HANDS_HOME", home)
	t.Setenv("GEMINI_SPACE_HOME", "")
	root := t.TempDir()
	handler := HandlerWith(runtime.New(1000, root), Options{
		Connect: "cloudflare", PublicBase: "https://space.example", ListenHost: "127.0.0.1",
		ListenPort: 7676, OwnerToken: "owner-password-ok", Workspace: root,
	})
	ts := httptest.NewServer(handler)
	defer ts.Close()

	token := ownerAccessToken(t, ts.URL)
	client := ts.Client()

	allowed := []string{"space.example", "space.example:443", ""}
	for _, host := range allowed {
		resp := postMCP(t, client, ts.URL+"/mcp", token, host)
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode == http.StatusForbidden || strings.Contains(string(body), "invalid Host") {
			t.Fatalf("host %q status %d body %s", host, resp.StatusCode, body)
		}
	}
	for _, host := range []string{"evil.example", "space.example.evil", "space.example:444"} {
		resp := postMCP(t, client, ts.URL+"/mcp", token, host)
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusForbidden || !strings.Contains(string(body), "invalid Host") {
			t.Fatalf("host %q status %d body %s", host, resp.StatusCode, body)
		}
	}
}

func ownerAccessToken(t *testing.T, base string) string {
	t.Helper()
	client := &http.Client{}
	regBody := `{"client_name":"Gemini","token_endpoint_auth_method":"none","redirect_uris":["https://oauth-redirect.googleusercontent.com/r/user_bound_custom-mcp"]}`
	reg, err := client.Post(base+"/register", "application/json", strings.NewReader(regBody))
	if err != nil {
		t.Fatal(err)
	}
	defer reg.Body.Close()
	var created map[string]any
	if err := json.NewDecoder(reg.Body).Decode(&created); err != nil {
		t.Fatal(err)
	}
	clientID, _ := created["client_id"].(string)
	if reg.StatusCode != http.StatusCreated || clientID == "" {
		t.Fatalf("register %d %#v", reg.StatusCode, created)
	}
	q := url.Values{}
	q.Set("client_id", clientID)
	q.Set("redirect_uri", "https://oauth-redirect.googleusercontent.com/r/user_bound_custom-mcp")
	q.Set("code_challenge", "verifier-1")
	q.Set("response_type", "code")
	q.Set("state", "st")
	authReq, err := http.NewRequest(http.MethodGet, base+"/authorize?"+q.Encode(), nil)
	if err != nil {
		t.Fatal(err)
	}
	noRedirect := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	authResp, err := noRedirect.Do(authReq)
	if err != nil {
		t.Fatal(err)
	}
	authResp.Body.Close()
	loc, err := url.Parse(authResp.Header.Get("Location"))
	if err != nil || authResp.StatusCode != http.StatusFound || loc.Query().Get("txn") == "" {
		t.Fatalf("authorize %d %q", authResp.StatusCode, authResp.Header.Get("Location"))
	}
	form := url.Values{}
	form.Set("txn", loc.Query().Get("txn"))
	form.Set("owner_token", "owner-password-ok")
	approveReq, err := http.NewRequest(http.MethodPost, base+"/oauth/approve", strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	approveReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	approveResp, err := noRedirect.Do(approveReq)
	if err != nil {
		t.Fatal(err)
	}
	approveResp.Body.Close()
	redirect, err := url.Parse(approveResp.Header.Get("Location"))
	if err != nil || approveResp.StatusCode != http.StatusSeeOther || redirect.Query().Get("code") == "" {
		t.Fatalf("approve %d %q", approveResp.StatusCode, approveResp.Header.Get("Location"))
	}
	tokenForm := url.Values{}
	tokenForm.Set("grant_type", "authorization_code")
	tokenForm.Set("code", redirect.Query().Get("code"))
	tokenForm.Set("code_verifier", "verifier-1")
	tokenForm.Set("client_id", clientID)
	tokenResp, err := client.Post(base+"/token", "application/x-www-form-urlencoded", strings.NewReader(tokenForm.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	defer tokenResp.Body.Close()
	var issued map[string]any
	if err := json.NewDecoder(tokenResp.Body).Decode(&issued); err != nil {
		t.Fatal(err)
	}
	access, _ := issued["access_token"].(string)
	if tokenResp.StatusCode != http.StatusOK || access == "" {
		t.Fatalf("token %d %#v", tokenResp.StatusCode, issued)
	}
	return access
}

func postMCP(t *testing.T, client *http.Client, endpoint, token, host string) *http.Response {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, endpoint, strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"ping"}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	if host != "" {
		req.Host = host
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	return resp
}

func TestMCPPublicHostWithStaticBearer(t *testing.T) {
	home := t.TempDir()
	t.Setenv("GEMINI_HANDS_HOME", home)
	t.Setenv("GEMINI_SPACE_HOME", "")
	root := t.TempDir()
	const staticToken = "static-secret-token"
	handler := HandlerWith(runtime.New(1000, root), Options{
		Connect:     "cloudflare",
		PublicBase:  "https://space.example",
		ListenHost:  "127.0.0.1",
		ListenPort:  7676,
		OwnerToken:  "owner-password-ok",
		BearerToken: staticToken,
		Workspace:   root,
	})
	ts := httptest.NewServer(handler)
	defer ts.Close()

	client := ts.Client()
	allowed := []string{"space.example", "space.example:443", ""}
	for _, endpoint := range []string{ts.URL + "/mcp", ts.URL + "/mcp/"} {
		for _, host := range allowed {
			resp := postMCP(t, client, endpoint, staticToken, host)
			body, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden || strings.Contains(string(body), "invalid Host") {
				t.Fatalf("endpoint %s host %q with static bearer status %d body %s", endpoint, host, resp.StatusCode, body)
			}
		}
	}
	for _, host := range []string{"evil.example", "space.example.evil", "space.example:444"} {
		resp := postMCP(t, client, ts.URL+"/mcp", staticToken, host)
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusForbidden || !strings.Contains(string(body), "invalid Host") {
			t.Fatalf("disallowed host %q with static bearer status %d body %s", host, resp.StatusCode, body)
		}
	}

	// Missing or invalid Bearer token must be rejected with 401 before MCP handling.
	for _, badToken := range []string{"", "wrong-token"} {
		req, err := http.NewRequest(http.MethodPost, ts.URL+"/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"ping"}`))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/json")
		if badToken != "" {
			req.Header.Set("Authorization", "Bearer "+badToken)
		}
		req.Host = "space.example"
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusUnauthorized {
			t.Fatalf("token %q on space.example expected 401, got %d", badToken, resp.StatusCode)
		}
		if www := resp.Header.Get("WWW-Authenticate"); !strings.HasPrefix(www, "Bearer ") {
			t.Fatalf("token %q expected Bearer WWW-Authenticate, got %q", badToken, www)
		}
	}

	// OAuth access token must continue to succeed on the configured public Host alongside static Bearer.
	oauthToken := ownerAccessToken(t, ts.URL)
	oauthResp := postMCP(t, client, ts.URL+"/mcp", oauthToken, "space.example")
	oauthBody, _ := io.ReadAll(oauthResp.Body)
	oauthResp.Body.Close()
	if oauthResp.StatusCode == http.StatusUnauthorized || oauthResp.StatusCode == http.StatusForbidden || strings.Contains(string(oauthBody), "invalid Host") {
		t.Fatalf("oauth token on space.example status %d body %s", oauthResp.StatusCode, oauthBody)
	}
}
