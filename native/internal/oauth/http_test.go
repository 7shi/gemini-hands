package oauth

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func TestAuthorizeBodyReachesApproval(t *testing.T) {
	p := New("owner-password-ok", "https://space.example", "", []string{
		"https://space.example/mcp",
		"http://127.0.0.1:7676/mcp",
	})
	mux := http.NewServeMux()
	p.Routes(mux, "https://space.example/mcp")
	client := registerGemini(t, mux)

	form := url.Values{}
	form.Set("client_id", client)
	form.Set("redirect_uri", "https://oauth-redirect.googleusercontent.com/r/user_bound_custom-mcp")
	form.Set("code_challenge", "challenge")
	form.Set("resource", "http://127.0.0.1:7676/mcp")
	form.Set("state", "st")
	form.Set("response_type", "code")
	form.Set("scope", "gemini-hands")
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/authorize", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	mux.ServeHTTP(rec, req)
	assertApproval(t, rec)

	body, _ := json.Marshal(map[string]string{
		"client_id": client, "redirect_uri": "https://oauth-redirect.googleusercontent.com/r/user_bound_custom-mcp",
		"code_challenge": "challenge", "resource": "https://space.example/mcp", "state": "json", "response_type": "code",
	})
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/authorize", strings.NewReader(string(body)))
	req.Header.Set("Content-Type", "application/json")
	mux.ServeHTTP(rec, req)
	assertApproval(t, rec)

	q := url.Values{}
	q.Set("client_id", client)
	q.Set("redirect_uri", "https://oauth-redirect.googleusercontent.com/r/user_bound_custom-mcp")
	q.Set("code_challenge", "challenge")
	q.Set("resource", "https://space.example/mcp")
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/authorize?"+q.Encode(), nil))
	assertApproval(t, rec)
}

func TestCORSAndProtectedResource(t *testing.T) {
	p := New("owner-password-ok", "https://space.example", "", []string{"https://space.example/mcp"})
	mux := http.NewServeMux()
	p.Routes(mux, "https://space.example/mcp")

	paths := []struct {
		path string
		get  bool
	}{
		{"/register", false},
		{"/token", false},
		{"/authorize", true},
		{"/.well-known/oauth-authorization-server", true},
		{"/.well-known/oauth-protected-resource", true},
		{"/.well-known/oauth-protected-resource/mcp", true},
	}
	for _, item := range paths {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodOptions, item.path, nil))
		if rec.Code == http.StatusMethodNotAllowed || strings.TrimSpace(rec.Body.String()) == "method" {
			t.Fatalf("OPTIONS %s -> %d %q", item.path, rec.Code, rec.Body.String())
		}
		if rec.Header().Get("Access-Control-Allow-Origin") != "*" {
			t.Fatalf("OPTIONS %s origin %q", item.path, rec.Header().Get("Access-Control-Allow-Origin"))
		}
		allow := rec.Header().Get("Access-Control-Allow-Methods")
		if !strings.Contains(allow, "POST") || !strings.Contains(allow, "OPTIONS") {
			t.Fatalf("OPTIONS %s methods %q", item.path, allow)
		}
		if item.get && !strings.Contains(allow, "GET") {
			t.Fatalf("OPTIONS %s should allow GET, got %q", item.path, allow)
		}
		if !strings.Contains(rec.Header().Get("Access-Control-Allow-Headers"), "Content-Type") {
			t.Fatalf("OPTIONS %s headers %q", item.path, rec.Header().Get("Access-Control-Allow-Headers"))
		}
	}

	for _, path := range []string{"/.well-known/oauth-protected-resource", "/.well-known/oauth-protected-resource/mcp"} {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("%s status %d", path, rec.Code)
		}
		var doc map[string]any
		if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil {
			t.Fatal(err)
		}
		if doc["resource"] != "https://space.example/mcp" {
			t.Fatalf("%s resource %#v", path, doc["resource"])
		}
		if rec.Header().Get("Access-Control-Allow-Origin") != "*" {
			t.Fatalf("%s missing CORS", path)
		}
	}
}

func TestRegisterCreated(t *testing.T) {
	p := New("owner-password-ok", "https://space.example", "", nil)
	mux := http.NewServeMux()
	p.Routes(mux, "https://space.example/mcp")
	body := `{
	  "client_name": "Gemini",
	  "token_endpoint_auth_method": "none",
	  "redirect_uris": ["https://oauth-redirect.googleusercontent.com/r/user_bound_custom-mcp"]
	}`
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/register", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("status %d body %s", rec.Code, rec.Body.String())
	}
	if rec.Header().Get("Access-Control-Allow-Origin") != "*" {
		t.Fatal("register response missing CORS")
	}
	var doc map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil {
		t.Fatal(err)
	}
	if doc["client_id"] == "" || doc["client_name"] != "Gemini" || doc["token_endpoint_auth_method"] != "none" {
		t.Fatalf("registration %#v", doc)
	}
	if _, ok := doc["client_secret"]; ok {
		t.Fatal("public client should not receive a secret")
	}
	grants, _ := doc["grant_types"].([]any)
	if len(grants) < 2 || grants[0] != "authorization_code" {
		t.Fatalf("grant_types %#v", doc["grant_types"])
	}
	issued, _ := doc["client_id_issued_at"].(float64)
	if issued <= 0 {
		t.Fatalf("client_id_issued_at %#v", doc["client_id_issued_at"])
	}
	responses, _ := doc["response_types"].([]any)
	if len(responses) != 1 || responses[0] != "code" {
		t.Fatalf("response_types %#v", doc["response_types"])
	}
}

func registerGemini(t *testing.T, handler http.Handler) string {
	t.Helper()
	body := `{"client_name":"Gemini","token_endpoint_auth_method":"none","redirect_uris":["https://oauth-redirect.googleusercontent.com/r/user_bound_custom-mcp"]}`
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/register", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("register %d %s", rec.Code, rec.Body.String())
	}
	var doc map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil {
		t.Fatal(err)
	}
	id, _ := doc["client_id"].(string)
	if id == "" {
		t.Fatalf("no client id in %s", rec.Body.String())
	}
	return id
}

func assertApproval(t *testing.T, rec *httptest.ResponseRecorder) {
	t.Helper()
	if rec.Code != http.StatusFound {
		t.Fatalf("status %d body %q", rec.Code, rec.Body.String())
	}
	if strings.Contains(rec.Body.String(), "unknown client") {
		t.Fatal("unknown client")
	}
	loc := rec.Header().Get("Location")
	if !strings.Contains(loc, "/oauth/approve?txn=") {
		t.Fatalf("location %q", loc)
	}
	if _, err := io.ReadAll(rec.Body); err != nil {
		t.Fatal(err)
	}
}
