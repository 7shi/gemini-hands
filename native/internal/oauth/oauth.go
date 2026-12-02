// Package oauth is the owner-password authorization server used by Gemini on the web.
package oauth

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"html"
	"net/url"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/luckfu/gemini-hands/native/internal/auth"
	"github.com/luckfu/gemini-hands/native/internal/i18n"
)

const (
	accessTTL          = 60 * 60
	refreshTTL         = 30 * 24 * 60 * 60
	codeTTL            = 5 * 60
	pendingTTL         = 10 * 60
	maxClients         = 256
	maxPending         = 256
	maxTokens          = 512
	maxApproveAttempts = 5
)

var googleRedirect = regexp.MustCompile(`(?i)^oauth-redirect(?:-[a-z0-9]+)?\.googleusercontent\.com$`)

var allowedHosts = map[string]struct{}{
	"gemini.google.com": {}, "oauth-redirect.googleusercontent.com": {},
	"oauth-redirect-sandbox.googleusercontent.com": {}, "oauth-redirect-test.googleusercontent.com": {},
	"localhost": {}, "127.0.0.1": {}, "::1": {},
}

// Client is a dynamically registered OAuth client.
type Client struct {
	ID        string   `json:"client_id"`
	Name      string   `json:"client_name,omitempty"`
	Redirects []string `json:"redirect_uris"`
}

// Code is a one-time authorization code.
type Code struct {
	Code          string   `json:"code"`
	ClientID      string   `json:"client_id"`
	Scopes        []string `json:"scopes"`
	ExpiresAt     float64  `json:"expires_at"`
	RedirectURI   string   `json:"redirect_uri"`
	CodeChallenge string   `json:"code_challenge"`
	Resource      string   `json:"resource"`
	State         string   `json:"state"`
}

// Token is an access or refresh token.
type Token struct {
	Token     string   `json:"token"`
	ClientID  string   `json:"client_id"`
	Scopes    []string `json:"scopes"`
	ExpiresAt int64    `json:"expires_at"`
	Resource  string   `json:"resource"`
}

// Issued is the token endpoint response.
type Issued struct {
	AccessToken  string `json:"access_token"`
	TokenType    string `json:"token_type"`
	ExpiresIn    int    `json:"expires_in"`
	Scope        string `json:"scope"`
	RefreshToken string `json:"refresh_token"`
}

type pending struct {
	Client    Client
	Scopes    []string
	Redirect  string
	Challenge string
	Resource  string
	State     string
	Expires   float64
	Attempts  int
}

type grace struct {
	Token Token
	Until float64
}

// Error is an OAuth or registration failure.
type Error struct {
	Code, Description string
}

func (e *Error) Error() string { return e.Code + ": " + e.Description }

// Provider stores clients, approval transactions, and tokens.
type Provider struct {
	mu           sync.Mutex
	OwnerToken   string
	ResourceURLs map[string]struct{}
	ApprovalBase string
	GraceSeconds float64
	StatePath    string
	clients      map[string]Client
	pending      map[string]*pending
	codes        map[string]*Code
	access       map[string]*Token
	refresh      map[string]*Token
	grace        map[string]*grace
}

// New loads persisted clients and tokens when path exists.
func New(owner, approvalBase, statePath string, resources []string) *Provider {
	set := map[string]struct{}{}
	for _, item := range resources {
		set[item] = struct{}{}
	}
	p := &Provider{
		OwnerToken: owner, ResourceURLs: set, ApprovalBase: strings.TrimRight(approvalBase, "/"),
		GraceSeconds: 300, StatePath: statePath,
		clients: map[string]Client{}, pending: map[string]*pending{},
		codes: map[string]*Code{}, access: map[string]*Token{}, refresh: map[string]*Token{},
		grace: map[string]*grace{},
	}
	p.load()
	return p
}

// RedirectAllowed reports whether an OAuth redirect URI may be registered.
func RedirectAllowed(raw string) bool {
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Hostname() == "" {
		return false
	}
	host := strings.ToLower(parsed.Hostname())
	if host == "localhost" || host == "127.0.0.1" || host == "::1" {
		return parsed.Scheme == "http" || parsed.Scheme == "https"
	}
	if parsed.Scheme != "https" {
		return false
	}
	if _, ok := allowedHosts[host]; ok {
		return true
	}
	return googleRedirect.MatchString(host)
}

// Register stores a client after checking every redirect URI.
func (p *Provider) Register(client Client) (Client, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if client.ID == "" {
		client.ID = secret(24)
	}
	for _, uri := range client.Redirects {
		if !RedirectAllowed(uri) {
			return Client{}, &Error{"invalid_redirect_uri", "Redirect host is not allowed: " + uri}
		}
	}
	if _, ok := p.clients[client.ID]; !ok && len(p.clients) >= maxClients {
		p.pruneLocked()
		if !p.evictIdle() {
			return Client{}, &Error{"invalid_client_metadata", "Client registration limit reached"}
		}
	}
	p.clients[client.ID] = client
	p.saveLocked()
	return client, nil
}

// Authorize starts an approval transaction and returns the approval page URL.
func (p *Provider) Authorize(client Client, redirect, challenge, resource, state string, scopes []string) (string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !RedirectAllowed(redirect) {
		return "", &Error{"invalid_request", "Redirect host is not allowed"}
	}
	if resource != "" {
		if _, ok := p.ResourceURLs[resource]; !ok {
			return "", &Error{"invalid_target", "Unknown OAuth resource"}
		}
	}
	p.prunePendingLocked()
	if len(p.pending) >= maxPending {
		return "", &Error{"temporarily_unavailable", "Too many pending authorization requests; try again later"}
	}
	txn := secret(24)
	if len(scopes) == 0 {
		scopes = []string{"gemini-hands"}
	}
	p.pending[txn] = &pending{
		Client: client, Scopes: scopes, Redirect: redirect, Challenge: challenge,
		Resource: resource, State: state, Expires: float64(time.Now().Unix()) + pendingTTL,
	}
	return p.ApprovalBase + "/oauth/approve?txn=" + url.QueryEscape(txn), nil
}

// ApprovalPage is the owner password form.
func (p *Provider) ApprovalPage(txn, message string) string {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.prunePendingLocked()
	item := p.pending[txn]
	if item == nil {
		return "<p>" + html.EscapeString(i18n.T("oauth.expired", nil)) + "</p>"
	}
	label := item.Client.Name
	if label == "" {
		label = item.Client.ID
	}
	if label == "" {
		label = "Unknown client"
	}
	errHTML := ""
	if message != "" {
		errHTML = "<p>" + html.EscapeString(message) + "</p>"
	}
	return "<!doctype html><meta charset=\"utf-8\"><title>" + html.EscapeString(i18n.T("oauth.title", nil)) + "</title><main><h1>" +
		html.EscapeString(i18n.T("oauth.title", nil)) + "</h1>" + errHTML +
		"<dl><dt>Client</dt><dd><code>" + html.EscapeString(label) + "</code></dd><dt>Redirect</dt><dd><code>" +
		html.EscapeString(item.Redirect) + "</code></dd><dt>Scopes</dt><dd><code>" +
		html.EscapeString(strings.Join(item.Scopes, " ")) + "</code></dd></dl><p>" +
		html.EscapeString(i18n.T("oauth.hint", nil)) + " <code>gemini-hands password</code></p><form method=\"post\"><input type=\"hidden\" name=\"txn\" value=\"" +
		html.EscapeString(txn) + "\"><label>" + html.EscapeString(i18n.T("oauth.password", nil)) +
		" <input name=\"owner_token\" type=\"password\" autofocus required></label><button type=\"submit\">" +
		html.EscapeString(i18n.T("oauth.approve", nil)) + "</button></form></main>"
}

// Approve checks the owner password and returns the redirect with the code.
func (p *Provider) Approve(txn, password string) (string, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.prunePendingLocked()
	item := p.pending[txn]
	if item == nil {
		return "", &Error{"invalid_request", "Unknown approval request"}
	}
	if !auth.Match(password, p.OwnerToken) {
		item.Attempts++
		if item.Attempts >= maxApproveAttempts {
			delete(p.pending, txn)
			return "", &Error{"access_denied", "Too many failed attempts; start authorization again"}
		}
		return "", &Error{"access_denied", "The owner password was not accepted"}
	}
	delete(p.pending, txn)
	p.pruneCodesLocked()
	code := secret(32)
	p.codes[code] = &Code{
		Code: code, ClientID: item.Client.ID, Scopes: item.Scopes,
		ExpiresAt: float64(time.Now().Unix()) + codeTTL, RedirectURI: item.Redirect,
		CodeChallenge: item.Challenge, Resource: item.Resource, State: item.State,
	}
	q := url.Values{}
	q.Set("code", code)
	if item.State != "" {
		q.Set("state", item.State)
	}
	sep := "?"
	if strings.Contains(item.Redirect, "?") {
		sep = "&"
	}
	return item.Redirect + sep + q.Encode(), nil
}

// ExchangeCode turns a code into tokens. verifier is required when a challenge was stored.
func (p *Provider) ExchangeCode(clientID, code, verifier string) (*Issued, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	found := p.codes[code]
	if found == nil || found.ExpiresAt < float64(time.Now().Unix()) || found.ClientID != clientID {
		return nil, &Error{"invalid_grant", "Unknown authorization code"}
	}
	if found.CodeChallenge != "" && !pkce(found.CodeChallenge, verifier) {
		return nil, &Error{"invalid_grant", "PKCE verification failed"}
	}
	delete(p.codes, code)
	return p.issueLocked(clientID, found.Scopes, found.Resource), nil
}

// ExchangeRefresh rotates a refresh token. The previous token stays valid during the grace window.
func (p *Provider) ExchangeRefresh(clientID, refresh string, scopes []string) (*Issued, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	found := p.loadRefreshLocked(clientID, refresh)
	if found == nil {
		return nil, &Error{"invalid_grant", "Unknown refresh token"}
	}
	until := float64(time.Now().Unix()) + p.GraceSeconds
	if existing := p.grace[refresh]; existing != nil {
		until = existing.Until
	}
	delete(p.refresh, refresh)
	p.grace[refresh] = &grace{Token: *found, Until: until}
	use := scopes
	if len(use) == 0 {
		use = found.Scopes
	}
	return p.issueLocked(clientID, use, found.Resource), nil
}

// ValidAccess reports whether a bearer token is current.
func (p *Provider) ValidAccess(token string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	found := p.access[token]
	if found == nil {
		return false
	}
	if found.ExpiresAt < time.Now().Unix() {
		delete(p.access, token)
		return false
	}
	return true
}

// Client returns a registered client.
func (p *Provider) Client(id string) (Client, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	c, ok := p.clients[id]
	return c, ok
}

func (p *Provider) loadRefreshLocked(clientID, token string) *Token {
	p.dropGraceLocked()
	if found := p.refresh[token]; found != nil {
		if found.ClientID != clientID || (found.ExpiresAt > 0 && found.ExpiresAt < time.Now().Unix()) {
			return nil
		}
		return found
	}
	if previous := p.grace[token]; previous != nil && previous.Until >= float64(time.Now().Unix()) && previous.Token.ClientID == clientID {
		return &previous.Token
	}
	return nil
}

func (p *Provider) issueLocked(clientID string, scopes []string, resource string) *Issued {
	p.pruneTokensLocked()
	access := secret(32)
	refresh := secret(32)
	now := time.Now().Unix()
	p.access[access] = &Token{Token: access, ClientID: clientID, Scopes: scopes, ExpiresAt: now + accessTTL, Resource: resource}
	p.refresh[refresh] = &Token{Token: refresh, ClientID: clientID, Scopes: scopes, ExpiresAt: now + refreshTTL, Resource: resource}
	p.saveLocked()
	return &Issued{AccessToken: access, TokenType: "Bearer", ExpiresIn: accessTTL, Scope: strings.Join(scopes, " "), RefreshToken: refresh}
}

func (p *Provider) evictIdle() bool {
	active := map[string]struct{}{}
	for _, item := range p.access {
		active[item.ClientID] = struct{}{}
	}
	for _, item := range p.refresh {
		active[item.ClientID] = struct{}{}
	}
	for _, item := range p.grace {
		active[item.Token.ClientID] = struct{}{}
	}
	for _, item := range p.codes {
		active[item.ClientID] = struct{}{}
	}
	for _, item := range p.pending {
		active[item.Client.ID] = struct{}{}
	}
	for id := range p.clients {
		if _, ok := active[id]; !ok {
			delete(p.clients, id)
			return true
		}
	}
	return false
}

func (p *Provider) pruneLocked() {
	p.prunePendingLocked()
	p.pruneCodesLocked()
	p.pruneTokensLocked()
}

func (p *Provider) prunePendingLocked() {
	now := float64(time.Now().Unix())
	for key, item := range p.pending {
		if item.Expires < now {
			delete(p.pending, key)
		}
	}
}

func (p *Provider) pruneCodesLocked() {
	now := float64(time.Now().Unix())
	for key, item := range p.codes {
		if item.ExpiresAt < now {
			delete(p.codes, key)
		}
	}
}

func (p *Provider) pruneTokensLocked() {
	now := time.Now().Unix()
	for _, store := range []map[string]*Token{p.access, p.refresh} {
		for key, item := range store {
			if item.ExpiresAt > 0 && item.ExpiresAt < now {
				delete(store, key)
			}
		}
		for len(store) >= maxTokens {
			for key := range store {
				delete(store, key)
				break
			}
		}
	}
	p.dropGraceLocked()
}

func (p *Provider) dropGraceLocked() {
	now := float64(time.Now().Unix())
	for key, item := range p.grace {
		if item.Until < now {
			delete(p.grace, key)
		}
	}
}

func (p *Provider) load() {
	if p.StatePath == "" {
		return
	}
	data, err := os.ReadFile(p.StatePath)
	if err != nil {
		return
	}
	var raw struct {
		Clients map[string]Client `json:"clients"`
		Access  map[string]*Token `json:"access_tokens"`
		Refresh map[string]*Token `json:"refresh_tokens"`
	}
	if json.Unmarshal(data, &raw) != nil {
		return
	}
	now := time.Now().Unix()
	for id, client := range raw.Clients {
		client.ID = id
		p.clients[id] = client
	}
	for tok, item := range raw.Access {
		if item != nil && item.ExpiresAt >= now {
			item.Token = tok
			p.access[tok] = item
		}
	}
	for tok, item := range raw.Refresh {
		if item != nil && item.ExpiresAt >= now {
			item.Token = tok
			p.refresh[tok] = item
		}
	}
}

func (p *Provider) saveLocked() {
	if p.StatePath == "" {
		return
	}
	payload := map[string]any{"clients": p.clients, "access_tokens": p.access, "refresh_tokens": p.refresh}
	body, err := json.MarshalIndent(payload, "", "  ")
	if err != nil {
		return
	}
	body = append(body, '\n')
	_ = os.MkdirAll(dirOf(p.StatePath), 0o700)
	temp := p.StatePath + ".tmp"
	if os.WriteFile(temp, body, 0o600) != nil {
		return
	}
	_ = os.Rename(temp, p.StatePath)
}

func dirOf(path string) string {
	if i := strings.LastIndex(path, "/"); i >= 0 {
		return path[:i]
	}
	return "."
}

func pkce(challenge, verifier string) bool {
	sum := sha256.Sum256([]byte(verifier))
	got := base64.RawURLEncoding.EncodeToString(sum[:])
	return got == challenge || challenge == verifier
}

func secret(n int) string {
	buf := make([]byte, n)
	_, _ = rand.Read(buf)
	return base64.RawURLEncoding.EncodeToString(buf)
}
