package oauth

import (
	"crypto/hmac"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	corsHeaders   = "Authorization, Content-Type, MCP-Protocol-Version"
	corsRegister  = "POST, OPTIONS"
	corsToken     = "POST, OPTIONS"
	corsAuthorize = "GET, POST, OPTIONS"
	corsMetadata  = "GET, POST, OPTIONS"
)

// clientAuthMethods are the token-endpoint authentication methods this server
// implements. Metadata advertises exactly this set. Registration rejects anything else.
var clientAuthMethods = []string{"client_secret_basic", "client_secret_post", "none"}

// Routes mounts the authorization server and approval form.
func (p *Provider) Routes(mux *http.ServeMux, resource string) {
	base := p.ApprovalBase
	metadata := func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			http.Error(w, "method", http.StatusMethodNotAllowed)
			return
		}
		writeJSON(w, map[string]any{
			"issuer": base, "authorization_endpoint": base + "/authorize",
			"token_endpoint": base + "/token", "registration_endpoint": base + "/register",
			"response_types_supported": []string{"code"}, "grant_types_supported": []string{"authorization_code", "refresh_token"},
			"code_challenge_methods_supported": []string{"S256"}, "scopes_supported": []string{"gemini-hands"},
			"token_endpoint_auth_methods_supported": clientAuthMethods,
		})
	}
	resourceDoc := func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			http.Error(w, "method", http.StatusMethodNotAllowed)
			return
		}
		writeJSON(w, map[string]any{
			"resource": resource, "authorization_servers": []string{p.ApprovalBase},
			"scopes_supported": []string{"gemini-hands"}, "bearer_methods_supported": []string{"header"},
		})
	}
	mux.HandleFunc("/.well-known/oauth-authorization-server", withCORS(corsMetadata, metadata))
	// RFC 9728: the origin-wide document and the path-aware /mcp document.
	mux.HandleFunc("/.well-known/oauth-protected-resource", withCORS(corsMetadata, resourceDoc))
	mux.HandleFunc("/.well-known/oauth-protected-resource/mcp", withCORS(corsMetadata, resourceDoc))
	mux.HandleFunc("/register", withCORS(corsRegister, p.register))
	mux.HandleFunc("/authorize", withCORS(corsAuthorize, p.authorize))
	mux.HandleFunc("/token", withCORS(corsToken, p.token))
	mux.HandleFunc("/oauth/approve", p.approveHTTP)
}

func withCORS(methods string, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Access-Control-Allow-Methods", methods)
		w.Header().Set("Access-Control-Allow-Headers", corsHeaders)
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next(w, r)
	}
}

func (p *Provider) register(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method", http.StatusMethodNotAllowed)
		return
	}
	var body struct {
		RedirectURIs            []string `json:"redirect_uris"`
		ClientName              string   `json:"client_name"`
		ClientID                string   `json:"client_id"`
		GrantTypes              []string `json:"grant_types"`
		ResponseTypes           []string `json:"response_types"`
		TokenEndpointAuthMethod string   `json:"token_endpoint_auth_method"`
		Scope                   string   `json:"scope"`
	}
	if json.NewDecoder(r.Body).Decode(&body) != nil {
		oauthErr(w, http.StatusBadRequest, "invalid_client_metadata", "body is not JSON")
		return
	}
	method := body.TokenEndpointAuthMethod
	switch method {
	case "":
		// Same default as the Python MCP SDK's registration handler.
		method = "client_secret_post"
	case "none", "client_secret_post", "client_secret_basic":
	default:
		oauthErr(w, http.StatusBadRequest, "invalid_client_metadata", "token_endpoint_auth_method is not supported")
		return
	}
	client := Client{ID: body.ClientID, Name: body.ClientName, Redirects: body.RedirectURIs, AuthMethod: method}
	if method != "none" {
		client.Secret = secret(32)
	}
	stored, err := p.Register(client)
	if err != nil {
		if oe, ok := err.(*Error); ok {
			oauthErr(w, http.StatusBadRequest, oe.Code, oe.Description)
			return
		}
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	grants := body.GrantTypes
	if len(grants) == 0 {
		grants = []string{"authorization_code", "refresh_token"}
	}
	responses := body.ResponseTypes
	if len(responses) == 0 {
		responses = []string{"code"}
	}
	redirects := stored.Redirects
	if redirects == nil {
		redirects = []string{}
	}
	payload := map[string]any{
		"client_id":                  stored.ID,
		"redirect_uris":              redirects,
		"grant_types":                grants,
		"response_types":             responses,
		"token_endpoint_auth_method": method,
		"client_id_issued_at":        time.Now().Unix(),
	}
	if stored.Name != "" {
		payload["client_name"] = stored.Name
	}
	if body.Scope != "" {
		payload["scope"] = body.Scope
	}
	if method != "none" {
		payload["client_secret"] = stored.Secret
		payload["client_secret_expires_at"] = 0
	}
	writeJSONCode(w, http.StatusCreated, payload)
}

func (p *Provider) authorize(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodPost {
		http.Error(w, "method", http.StatusMethodNotAllowed)
		return
	}
	q := authorizeValues(r)
	client, ok := p.Client(q.Get("client_id"))
	if !ok {
		http.Error(w, "unknown client", http.StatusBadRequest)
		return
	}
	scopes := strings.Fields(q.Get("scope"))
	target, err := p.Authorize(client, q.Get("redirect_uri"), q.Get("code_challenge"), q.Get("resource"), q.Get("state"), scopes)
	if err != nil {
		if oe, ok := err.(*Error); ok {
			oauthErr(w, http.StatusBadRequest, oe.Code, oe.Description)
			return
		}
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	http.Redirect(w, r, target, http.StatusFound)
}

// authorizeValues reads GET query parameters and, for POST, form or JSON bodies.
// Body values replace the same query key so a registered client that puts
// client_id only in the body is not treated as unknown.
func authorizeValues(r *http.Request) url.Values {
	out := url.Values{}
	for key, values := range r.URL.Query() {
		for _, value := range values {
			out.Add(key, value)
		}
	}
	if r.Method != http.MethodPost {
		return out
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		return out
	}
	trimmed := strings.TrimSpace(string(body))
	if trimmed == "" {
		return out
	}
	ct := strings.ToLower(r.Header.Get("Content-Type"))
	if strings.Contains(ct, "json") || (!strings.Contains(ct, "form") && trimmed[0] == '{') {
		var raw map[string]any
		if json.Unmarshal([]byte(trimmed), &raw) == nil {
			for key, value := range raw {
				out.Set(key, paramString(value))
			}
			return out
		}
		if strings.Contains(ct, "json") {
			return out
		}
	}
	parsed, err := url.ParseQuery(trimmed)
	if err != nil {
		return out
	}
	for key, values := range parsed {
		if len(values) == 0 {
			continue
		}
		out.Set(key, values[len(values)-1])
	}
	return out
}

func paramString(value any) string {
	switch typed := value.(type) {
	case string:
		return typed
	case float64:
		if typed == float64(int64(typed)) {
			return strconv.FormatInt(int64(typed), 10)
		}
		return strconv.FormatFloat(typed, 'f', -1, 64)
	case bool:
		return strconv.FormatBool(typed)
	case []any:
		parts := make([]string, 0, len(typed))
		for _, item := range typed {
			parts = append(parts, paramString(item))
		}
		return strings.Join(parts, " ")
	default:
		if value == nil {
			return ""
		}
		encoded, err := json.Marshal(value)
		if err != nil {
			return ""
		}
		return string(encoded)
	}
}

func (p *Provider) token(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method", http.StatusMethodNotAllowed)
		return
	}
	body, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	values, _ := url.ParseQuery(string(body))
	if strings.Contains(strings.ToLower(r.Header.Get("Content-Type")), "json") {
		var raw map[string]string
		_ = json.Unmarshal(body, &raw)
		for k, v := range raw {
			values.Set(k, v)
		}
	}
	clientID, clientSecret, err := clientCredentials(r, values)
	if err != nil {
		writeTokenError(w, err)
		return
	}
	if _, err := p.authenticateClient(clientID, clientSecret); err != nil {
		writeTokenError(w, err)
		return
	}
	switch values.Get("grant_type") {
	case "authorization_code":
		issued, err := p.ExchangeCode(clientID, values.Get("code"), values.Get("code_verifier"))
		if err != nil {
			writeTokenError(w, err)
			return
		}
		writeJSON(w, issued)
	case "refresh_token":
		issued, err := p.ExchangeRefresh(clientID, values.Get("refresh_token"), strings.Fields(values.Get("scope")))
		if err != nil {
			writeTokenError(w, err)
			return
		}
		writeJSON(w, issued)
	default:
		oauthErr(w, http.StatusBadRequest, "unsupported_grant_type", values.Get("grant_type"))
	}
}

// clientCredentials reads the client id and secret from the form body, HTTP
// Basic, or both. Gemini Web sends Basic and omits client_id from the body;
// other clients send client_secret_post. When both are present they must agree.
// RFC 6749 §2.3.1 percent-encodes the Basic user-id and password.
func clientCredentials(r *http.Request, form url.Values) (string, string, *Error) {
	formID := form.Get("client_id")
	formSecret := form.Get("client_secret")
	basicID, basicSecret, basic, malformed := parseBasic(r)
	if malformed {
		return "", "", &Error{"invalid_client", "Authorization header is not valid HTTP Basic"}
	}
	if basic {
		if formID != "" && formID != basicID {
			return "", "", &Error{"invalid_request", "client_id does not match HTTP Basic"}
		}
		if formSecret != "" && formSecret != basicSecret {
			return "", "", &Error{"invalid_request", "client_secret does not match HTTP Basic"}
		}
		if formID == "" {
			formID = basicID
		}
		if formSecret == "" {
			formSecret = basicSecret
		}
	}
	if formID == "" {
		return "", "", &Error{"invalid_request", "client_id is required"}
	}
	return formID, formSecret, nil
}

func parseBasic(r *http.Request) (id, secret string, present, malformed bool) {
	header := strings.TrimSpace(r.Header.Get("Authorization"))
	if header == "" {
		return "", "", false, false
	}
	scheme, rest, ok := strings.Cut(header, " ")
	if !ok || !strings.EqualFold(scheme, "Basic") {
		return "", "", false, false
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(rest))
	if err != nil {
		raw, err = base64.RawStdEncoding.DecodeString(strings.TrimSpace(rest))
	}
	if err != nil {
		return "", "", true, true
	}
	user, pass, ok := strings.Cut(string(raw), ":")
	if !ok {
		return "", "", true, true
	}
	user, errUser := url.QueryUnescape(user)
	pass, errPass := url.QueryUnescape(pass)
	if errUser != nil || errPass != nil {
		return "", "", true, true
	}
	return user, pass, true, false
}

// authenticateClient checks a confidential client's secret. Public clients
// (method none, or a client stored before secrets were persisted) have no secret.
// A confidential method with no stored secret is rejected: nothing would be checked.
func (p *Provider) authenticateClient(id, secret string) (Client, *Error) {
	client, ok := p.Client(id)
	if !ok {
		return Client{}, &Error{"invalid_client", "Client authentication failed"}
	}
	if client.AuthMethod != "" && client.AuthMethod != "none" && client.Secret == "" {
		return Client{}, &Error{"invalid_client", "Client authentication failed"}
	}
	if client.Secret != "" && !hmac.Equal([]byte(client.Secret), []byte(secret)) {
		return Client{}, &Error{"invalid_client", "Client authentication failed"}
	}
	return client, nil
}

func writeTokenError(w http.ResponseWriter, err error) {
	oe, ok := err.(*Error)
	if !ok {
		oauthErr(w, http.StatusBadRequest, "invalid_grant", err.Error())
		return
	}
	status := http.StatusBadRequest
	if oe.Code == "invalid_client" {
		status = http.StatusUnauthorized
		w.Header().Set("WWW-Authenticate", `Basic realm="gemini-hands"`)
	}
	oauthErr(w, status, oe.Code, oe.Description)
}

func (p *Provider) approveHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(p.ApprovalPage(r.URL.Query().Get("txn"), "")))
		return
	}
	_ = r.ParseForm()
	txn := r.FormValue("txn")
	target, err := p.Approve(txn, r.FormValue("owner_token"))
	if err != nil {
		desc := err.Error()
		if oe, ok := err.(*Error); ok {
			desc = oe.Description
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(p.ApprovalPage(txn, desc)))
		return
	}
	http.Redirect(w, r, target, http.StatusSeeOther)
}

func writeJSON(w http.ResponseWriter, v any) {
	writeJSONCode(w, http.StatusOK, v)
}

func writeJSONCode(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
}

func oauthErr(w http.ResponseWriter, status int, code, desc string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": code, "error_description": desc})
}
