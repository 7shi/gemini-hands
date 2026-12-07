package oauth

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

const redirectURI = "https://oauth-redirect.googleusercontent.com/r/user_bound_custom-mcp"

func TestMetadataAdvertisesClientAuthMethods(t *testing.T) {
	p := New("owner-password-ok", "https://space.example", "", nil)
	mux := http.NewServeMux()
	p.Routes(mux, "https://space.example/mcp")
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/.well-known/oauth-authorization-server", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d %s", rec.Code, rec.Body.String())
	}
	var doc map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil {
		t.Fatal(err)
	}
	got, _ := doc["token_endpoint_auth_methods_supported"].([]any)
	want := map[string]bool{"client_secret_basic": false, "client_secret_post": false, "none": false}
	for _, item := range got {
		text, _ := item.(string)
		if _, ok := want[text]; !ok {
			t.Fatalf("unexpected method %q in %#v", text, got)
		}
		want[text] = true
	}
	for method, seen := range want {
		if !seen {
			t.Fatalf("metadata missing %s: %#v", method, got)
		}
	}
}

func TestRegisterRejectsUnknownClientAuth(t *testing.T) {
	p := New("owner-password-ok", "https://space.example", "", nil)
	mux := http.NewServeMux()
	p.Routes(mux, "https://space.example/mcp")
	body := `{"client_name":"Gemini","token_endpoint_auth_method":"private_key_jwt","redirect_uris":["` + redirectURI + `"]}`
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/register", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	mux.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status %d %s", rec.Code, rec.Body.String())
	}
	var doc map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil {
		t.Fatal(err)
	}
	if doc["error"] != "invalid_client_metadata" {
		t.Fatalf("error %#v", doc)
	}
}

func TestAuthorizationCodeAndRefreshAcceptBasicAndForm(t *testing.T) {
	for _, method := range []string{"client_secret_basic", "client_secret_post"} {
		t.Run(method, func(t *testing.T) {
			p := New("owner-password-ok", "https://space.example", t.TempDir()+"/oauth.json", nil)
			mux := http.NewServeMux()
			p.Routes(mux, "https://space.example/mcp")
			id, secret := registerConfidential(t, mux, method)

			// Gemini sends Authorization: Basic and leaves client_id out of the body.
			access := exchangeCode(t, mux, id, secret, true)
			refreshForm(t, mux, id, secret, access.Refresh, false)

			access = exchangeCode(t, mux, id, secret, false)
			refreshForm(t, mux, id, secret, access.Refresh, true)

			reloaded := New("owner-password-ok", "https://space.example", p.StatePath, nil)
			stored, ok := reloaded.Client(id)
			if !ok || stored.Secret != secret || stored.AuthMethod != method {
				t.Fatalf("persisted client %+v ok=%v", stored, ok)
			}
		})
	}
}

func TestPublicClientAcceptsBasicAndFormWithoutSecret(t *testing.T) {
	p := New("owner-password-ok", "https://space.example", "", nil)
	mux := http.NewServeMux()
	p.Routes(mux, "https://space.example/mcp")
	id := registerGemini(t, mux)
	exchangeCode(t, mux, id, "", false)
	access := exchangeCode(t, mux, id, "", true)
	refreshForm(t, mux, id, "", access.Refresh, false)
}

func TestTokenRejectsBadClientAuth(t *testing.T) {
	p := New("owner-password-ok", "https://space.example", "", nil)
	mux := http.NewServeMux()
	p.Routes(mux, "https://space.example/mcp")
	id, secret := registerConfidential(t, mux, "client_secret_basic")
	code := approveCode(t, mux, id)

	rec := postToken(t, mux, tokenBody(code, ""), id, "wrong-secret", true)
	assertOAuthError(t, rec, http.StatusUnauthorized, "invalid_client")
	if rec.Header().Get("WWW-Authenticate") == "" {
		t.Fatal("invalid_client missing WWW-Authenticate")
	}

	code = approveCode(t, mux, id)
	form := tokenBody(code, id)
	form.Set("client_secret", "wrong-secret")
	rec = postToken(t, mux, form, id, secret, false)
	assertOAuthError(t, rec, http.StatusUnauthorized, "invalid_client")

	code = approveCode(t, mux, id)
	rec = postToken(t, mux, tokenBody(code, ""), "", "", false)
	assertOAuthError(t, rec, http.StatusBadRequest, "invalid_request")

	code = approveCode(t, mux, id)
	body := tokenBody(code, "")
	body.Set("client_id", "someone-else")
	rec = postToken(t, mux, body, id, secret, true)
	assertOAuthError(t, rec, http.StatusBadRequest, "invalid_request")

	code = approveCode(t, mux, id)
	body = tokenBody(code, "")
	body.Set("client_id", id)
	body.Set("client_secret", "not-"+secret)
	rec = postToken(t, mux, body, id, secret, true)
	assertOAuthError(t, rec, http.StatusBadRequest, "invalid_request")

	rec = httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/token", strings.NewReader("grant_type=authorization_code&code=nope"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Authorization", "Basic !!!")
	mux.ServeHTTP(rec, req)
	assertOAuthError(t, rec, http.StatusUnauthorized, "invalid_client")
}

func TestBasicRoundTripEncodesTheSecret(t *testing.T) {
	p := New("owner-password-ok", "https://space.example", "", nil)
	if _, err := p.Register(Client{
		ID: "app", Name: "Gemini", AuthMethod: "client_secret_basic", Secret: "p@ss word",
		Redirects: []string{redirectURI},
	}); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	p.Routes(mux, "https://space.example/mcp")
	exchangeCode(t, mux, "app", "p@ss word", true)
}

type issuedTokens struct {
	Access  string
	Refresh string
}

func registerConfidential(t *testing.T, handler http.Handler, method string) (string, string) {
	t.Helper()
	body := `{"client_name":"Gemini","token_endpoint_auth_method":"` + method + `","redirect_uris":["` + redirectURI + `"]}`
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
	secret, _ := doc["client_secret"].(string)
	if id == "" || secret == "" || doc["token_endpoint_auth_method"] != method {
		t.Fatalf("registration %#v", doc)
	}
	return id, secret
}

func exchangeCode(t *testing.T, handler http.Handler, id, secret string, basic bool) issuedTokens {
	t.Helper()
	code := approveCode(t, handler, id)
	body := tokenBody(code, "")
	if !basic {
		body.Set("client_id", id)
		if secret != "" {
			body.Set("client_secret", secret)
		}
	}
	rec := postToken(t, handler, body, id, secret, basic)
	if rec.Code != http.StatusOK {
		t.Fatalf("token basic=%v status %d %s", basic, rec.Code, rec.Body.String())
	}
	var doc map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil {
		t.Fatal(err)
	}
	access, _ := doc["access_token"].(string)
	refresh, _ := doc["refresh_token"].(string)
	if access == "" || refresh == "" || doc["token_type"] != "Bearer" {
		t.Fatalf("issued %#v", doc)
	}
	return issuedTokens{Access: access, Refresh: refresh}
}

func refreshForm(t *testing.T, handler http.Handler, id, secret, refresh string, basic bool) {
	t.Helper()
	body := url.Values{}
	body.Set("grant_type", "refresh_token")
	body.Set("refresh_token", refresh)
	if !basic {
		body.Set("client_id", id)
		if secret != "" {
			body.Set("client_secret", secret)
		}
	}
	rec := postToken(t, handler, body, id, secret, basic)
	if rec.Code != http.StatusOK {
		t.Fatalf("refresh basic=%v status %d %s", basic, rec.Code, rec.Body.String())
	}
	var doc map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil {
		t.Fatal(err)
	}
	if doc["access_token"] == "" || doc["refresh_token"] == "" {
		t.Fatalf("refresh %#v", doc)
	}
}

func approveCode(t *testing.T, handler http.Handler, clientID string) string {
	t.Helper()
	q := url.Values{}
	q.Set("client_id", clientID)
	q.Set("redirect_uri", redirectURI)
	q.Set("code_challenge", s256("verifier-1"))
	q.Set("code_challenge_method", "S256")
	q.Set("response_type", "code")
	q.Set("state", "st")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/authorize?"+q.Encode(), nil))
	if rec.Code != http.StatusFound {
		t.Fatalf("authorize %d %s", rec.Code, rec.Body.String())
	}
	txn := mustQuery(rec.Header().Get("Location"), "txn")
	if txn == "" {
		t.Fatalf("approval location %q", rec.Header().Get("Location"))
	}
	form := url.Values{}
	form.Set("txn", txn)
	form.Set("owner_token", "owner-password-ok")
	rec = httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/oauth/approve", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("approve %d %s", rec.Code, rec.Body.String())
	}
	code := mustQuery(rec.Header().Get("Location"), "code")
	if code == "" {
		t.Fatalf("redirect %q", rec.Header().Get("Location"))
	}
	return code
}

func tokenBody(code, clientID string) url.Values {
	body := url.Values{}
	body.Set("grant_type", "authorization_code")
	body.Set("code", code)
	body.Set("code_verifier", "verifier-1")
	body.Set("redirect_uri", redirectURI)
	if clientID != "" {
		body.Set("client_id", clientID)
	}
	return body
}

func postToken(t *testing.T, handler http.Handler, body url.Values, id, secret string, basic bool) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/token", strings.NewReader(body.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded; charset=UTF-8")
	if basic {
		req.Header.Set("Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte(url.QueryEscape(id)+":"+url.QueryEscape(secret))))
	}
	handler.ServeHTTP(rec, req)
	return rec
}

func assertOAuthError(t *testing.T, rec *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	if rec.Code != status {
		t.Fatalf("status %d body %s", rec.Code, rec.Body.String())
	}
	var doc map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &doc); err != nil {
		t.Fatal(err)
	}
	if doc["error"] != code || doc["error_description"] == "" {
		t.Fatalf("oauth error %#v", doc)
	}
}

func s256(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}
