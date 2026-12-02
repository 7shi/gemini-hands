package oauth

import (
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
)

// Routes mounts the authorization server and approval form.
func (p *Provider) Routes(mux *http.ServeMux, resource string) {
	mux.HandleFunc("/.well-known/oauth-authorization-server", func(w http.ResponseWriter, r *http.Request) {
		base := p.ApprovalBase
		writeJSON(w, map[string]any{
			"issuer": base, "authorization_endpoint": base + "/authorize",
			"token_endpoint": base + "/token", "registration_endpoint": base + "/register",
			"response_types_supported": []string{"code"}, "grant_types_supported": []string{"authorization_code", "refresh_token"},
			"code_challenge_methods_supported": []string{"S256"}, "scopes_supported": []string{"gemini-hands"},
		})
	})
	mux.HandleFunc("/.well-known/oauth-protected-resource", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]any{
			"resource": resource, "authorization_servers": []string{p.ApprovalBase},
			"scopes_supported": []string{"gemini-hands"}, "bearer_methods_supported": []string{"header"},
		})
	})
	mux.HandleFunc("/register", p.register)
	mux.HandleFunc("/authorize", p.authorize)
	mux.HandleFunc("/token", p.token)
	mux.HandleFunc("/oauth/approve", p.approveHTTP)
}

func (p *Provider) register(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method", http.StatusMethodNotAllowed)
		return
	}
	var body struct {
		RedirectURIs []string `json:"redirect_uris"`
		ClientName   string   `json:"client_name"`
		ClientID     string   `json:"client_id"`
	}
	if json.NewDecoder(r.Body).Decode(&body) != nil {
		oauthErr(w, http.StatusBadRequest, "invalid_client_metadata", "body is not JSON")
		return
	}
	client := Client{ID: body.ClientID, Name: body.ClientName, Redirects: body.RedirectURIs}
	stored, err := p.Register(client)
	if err != nil {
		if oe, ok := err.(*Error); ok {
			oauthErr(w, http.StatusBadRequest, oe.Code, oe.Description)
			return
		}
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	writeJSON(w, map[string]any{"client_id": stored.ID, "client_name": stored.Name, "redirect_uris": stored.Redirects})
}

func (p *Provider) authorize(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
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

func (p *Provider) token(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method", http.StatusMethodNotAllowed)
		return
	}
	body, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	values, _ := url.ParseQuery(string(body))
	if strings.Contains(r.Header.Get("Content-Type"), "json") {
		var raw map[string]string
		_ = json.Unmarshal(body, &raw)
		for k, v := range raw {
			values.Set(k, v)
		}
	}
	switch values.Get("grant_type") {
	case "authorization_code":
		issued, err := p.ExchangeCode(values.Get("client_id"), values.Get("code"), values.Get("code_verifier"))
		if err != nil {
			oauthErr(w, http.StatusBadRequest, "invalid_grant", err.Error())
			return
		}
		writeJSON(w, issued)
	case "refresh_token":
		issued, err := p.ExchangeRefresh(values.Get("client_id"), values.Get("refresh_token"), strings.Fields(values.Get("scope")))
		if err != nil {
			oauthErr(w, http.StatusBadRequest, "invalid_grant", err.Error())
			return
		}
		writeJSON(w, issued)
	default:
		oauthErr(w, http.StatusBadRequest, "unsupported_grant_type", values.Get("grant_type"))
	}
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
	w.Header().Set("Content-Type", "application/json")
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
}

func oauthErr(w http.ResponseWriter, status int, code, desc string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": code, "error_description": desc})
}
