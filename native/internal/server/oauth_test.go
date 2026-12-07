package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/luckfu/gemini-hands/native/internal/config"
	"github.com/luckfu/gemini-hands/native/internal/runtime"
)

func TestOAuthClientSurvivesNewProcess(t *testing.T) {
	home := t.TempDir()
	t.Setenv("GEMINI_HANDS_HOME", home)
	t.Setenv("GEMINI_SPACE_HOME", "")
	root := t.TempDir()
	opt := Options{
		Connect: "public", PublicBase: "https://space.example", ListenHost: "0.0.0.0",
		ListenPort: 8765, OwnerToken: "owner-password-ok", Workspace: root,
	}
	first := HandlerWith(runtime.New(1000, root), opt)
	body := `{
	  "client_name": "Gemini",
	  "token_endpoint_auth_method": "none",
	  "redirect_uris": [
	    "https://oauth-redirect.googleusercontent.com/r/user_bound_custom-mcp",
	    "https://oauth-redirect-sandbox.googleusercontent.com/r/user_bound_custom-mcp"
	  ]
	}`
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/register", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	first.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("register %d %s", rec.Code, rec.Body.String())
	}
	if rec.Header().Get("Access-Control-Allow-Origin") != "*" {
		t.Fatal("register missing CORS")
	}
	var created map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	clientID, _ := created["client_id"].(string)
	if clientID == "" || created["token_endpoint_auth_method"] != "none" {
		t.Fatalf("created %#v", created)
	}
	statePath := filepath.Join(config.Dir(), "oauth.json")
	saved, err := os.ReadFile(statePath)
	if err != nil || !strings.Contains(string(saved), clientID) {
		t.Fatalf("oauth.json not written: %v %s", err, saved)
	}

	// A new HandlerWith is a new process: it must load oauth.json, not start empty.
	second := HandlerWith(runtime.New(1000, root), opt)
	q := url.Values{}
	q.Set("client_id", clientID)
	q.Set("redirect_uri", "https://oauth-redirect.googleusercontent.com/r/user_bound_custom-mcp")
	q.Set("code_challenge", "challenge")
	q.Set("resource", "http://127.0.0.1:8765/mcp")
	q.Set("state", "st")
	q.Set("response_type", "code")
	rec = httptest.NewRecorder()
	second.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/authorize?"+q.Encode(), nil))
	if rec.Code != http.StatusFound {
		t.Fatalf("restarted authorize %d %s", rec.Code, rec.Body.String())
	}
	loc := rec.Header().Get("Location")
	parsed, err := url.Parse(loc)
	if err != nil || !strings.Contains(parsed.Path, "/oauth/approve") || parsed.Query().Get("txn") == "" {
		t.Fatalf("location %q", loc)
	}
	page := httptest.NewRecorder()
	second.ServeHTTP(page, httptest.NewRequest(http.MethodGet, parsed.RequestURI(), nil))
	if page.Code != http.StatusOK || !strings.Contains(page.Body.String(), "owner_token") {
		t.Fatalf("approval page %d %s", page.Code, page.Body.String())
	}
	if strings.Contains(page.Body.String(), "unknown client") {
		t.Fatal("approval page was the unknown client error")
	}

	// Same client, parameters only in a form body.
	form := url.Values{}
	form.Set("client_id", clientID)
	form.Set("redirect_uri", "https://oauth-redirect.googleusercontent.com/r/user_bound_custom-mcp")
	form.Set("code_challenge", "challenge")
	form.Set("resource", "http://127.0.0.1:8765/mcp")
	form.Set("state", "body")
	rec = httptest.NewRecorder()
	post := httptest.NewRequest(http.MethodPost, "/authorize", strings.NewReader(form.Encode()))
	post.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	second.ServeHTTP(rec, post)
	if rec.Code != http.StatusFound || strings.Contains(rec.Body.String(), "unknown client") {
		t.Fatalf("form authorize %d %s", rec.Code, rec.Body.String())
	}
}

func TestProtectedResourceMetadataAndCORS(t *testing.T) {
	t.Setenv("GEMINI_HANDS_HOME", t.TempDir())
	t.Setenv("GEMINI_SPACE_HOME", "")
	root := t.TempDir()
	handler := HandlerWith(runtime.New(1000, root), Options{
		Connect: "public", PublicBase: "https://space.example/", ListenHost: "0.0.0.0",
		ListenPort: 8765, OwnerToken: "pw", Workspace: root,
	})
	for _, path := range []string{"/.well-known/oauth-protected-resource", "/.well-known/oauth-protected-resource/mcp"} {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("%s %d %s", path, rec.Code, rec.Body.String())
		}
		var doc map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil {
			t.Fatal(err)
		}
		if doc["resource"] != "https://space.example/mcp" {
			t.Fatalf("%s resource %#v", path, doc["resource"])
		}
	}
	opt := httptest.NewRecorder()
	handler.ServeHTTP(opt, httptest.NewRequest(http.MethodOptions, "/register", nil))
	if opt.Code == http.StatusMethodNotAllowed || strings.Contains(opt.Body.String(), "method") {
		t.Fatalf("OPTIONS /register %d %q", opt.Code, opt.Body.String())
	}
	if opt.Header().Get("Access-Control-Allow-Origin") != "*" ||
		!strings.Contains(opt.Header().Get("Access-Control-Allow-Methods"), "POST") ||
		!strings.Contains(opt.Header().Get("Access-Control-Allow-Headers"), "Content-Type") {
		t.Fatalf("CORS headers: %#v", opt.Header())
	}
	unauth := httptest.NewRecorder()
	handler.ServeHTTP(unauth, httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(`{}`)))
	if unauth.Code != http.StatusUnauthorized {
		t.Fatalf("mcp status %d", unauth.Code)
	}
	want := `resource_metadata="https://space.example/.well-known/oauth-protected-resource/mcp"`
	if !strings.Contains(unauth.Header().Get("WWW-Authenticate"), want) {
		t.Fatalf("WWW-Authenticate %q", unauth.Header().Get("WWW-Authenticate"))
	}
}

func TestLocalSkipsOAuth(t *testing.T) {
	root := t.TempDir()
	handler := Handler(runtime.New(1000, root), "127.0.0.1", 7676)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/register", strings.NewReader(`{}`)))
	if rec.Code != http.StatusNotFound {
		t.Fatalf("local /register %d", rec.Code)
	}
	mcpRec := httptest.NewRecorder()
	handler.ServeHTTP(mcpRec, httptest.NewRequest(http.MethodGet, "/mcp", nil))
	if mcpRec.Code == http.StatusUnauthorized {
		t.Fatal("local /mcp required a bearer token")
	}
}

func TestStaticBearerTokenAlongsideOAuth(t *testing.T) {
	t.Setenv("GEMINI_HANDS_HOME", t.TempDir())
	t.Setenv("GEMINI_SPACE_HOME", "")
	root := t.TempDir()
	staticTok := "gh_test_static_bearer_token_123456"
	handler := HandlerWith(runtime.New(1000, root), Options{
		Connect:     "cloudflare",
		PublicBase:  "https://mcp.example.com",
		ListenHost:  "127.0.0.1",
		ListenPort:  8766,
		OwnerToken:  "owner-password-ok",
		BearerToken: staticTok,
		Workspace:   root,
	})

	// Missing Authorization header -> 401 with OAuth resource metadata challenge
	unauth := httptest.NewRecorder()
	handler.ServeHTTP(unauth, httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(`{}`)))
	if unauth.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 without token, got %d", unauth.Code)
	}
	if !strings.Contains(unauth.Header().Get("WWW-Authenticate"), "https://mcp.example.com/.well-known/oauth-protected-resource/mcp") {
		t.Fatalf("missing resource_metadata in WWW-Authenticate: %q", unauth.Header().Get("WWW-Authenticate"))
	}

	// Wrong Bearer token -> 401
	wrong := httptest.NewRecorder()
	wrongReq := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(`{}`))
	wrongReq.Header.Set("Authorization", "Bearer wrong-token")
	handler.ServeHTTP(wrong, wrongReq)
	if wrong.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 with wrong token, got %d", wrong.Code)
	}

	// Valid static Bearer token -> passes auth gate (reaches MCP handler)
	initBody := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26","capabilities":{},"clientInfo":{"name":"test","version":"1.0"}}}`
	okRec := httptest.NewRecorder()
	okReq := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(initBody))
	okReq.Header.Set("Authorization", "Bearer "+staticTok)
	okReq.Header.Set("Content-Type", "application/json")
	okReq.Header.Set("Accept", "application/json, text/event-stream")
	handler.ServeHTTP(okRec, okReq)
	if okRec.Code == http.StatusUnauthorized {
		t.Fatalf("static Bearer token was rejected: %d %s", okRec.Code, okRec.Body.String())
	}

	// server_info reports cloudflare connect and publicMcp
	info := httpInfo(runtime.New(1000, root), "cloudflare", "https://mcp.example.com", "127.0.0.1", 8766)
	if !strings.Contains(info, `"connect":"cloudflare"`) || !strings.Contains(info, `"publicMcp":"https://mcp.example.com/mcp"`) {
		t.Fatalf("unexpected httpInfo: %s", info)
	}
}
