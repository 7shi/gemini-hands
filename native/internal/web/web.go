package web

import (
	"crypto/rand"
	"encoding/base64"
	"html"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/luckfu/gemini-hands/native/internal/auth"
	"github.com/luckfu/gemini-hands/native/internal/i18n"
	"github.com/luckfu/gemini-hands/native/internal/runtime"
)

const (
	cookieName    = "gemini_hands_web"
	sessionTTL    = 12 * time.Hour
	maxSessions   = 64
	maxFailures   = 10
	failureWindow = time.Minute
	maxTracked    = 256
)

// Gate protects the audit page with the owner password.
type Gate struct {
	mu       sync.Mutex
	owner    string
	rt       *runtime.Runtime
	sessions map[string]time.Time
	failures map[string][]time.Time
	secure   bool
}

// NewGate returns a gate. secure sets the Secure cookie attribute.
func NewGate(owner string, rt *runtime.Runtime, secure bool) *Gate {
	return &Gate{owner: owner, rt: rt, sessions: map[string]time.Time{}, failures: map[string][]time.Time{}, secure: secure}
}

// Routes mounts /web and the icon files.
func (g *Gate) Routes(mux *http.ServeMux) {
	mux.HandleFunc("/web/login", g.login)
	mux.HandleFunc("/web", g.page)
	mux.HandleFunc("/web/", g.page)
	mux.HandleFunc("/web/approve", g.decide(true))
	mux.HandleFunc("/web/deny", g.decide(false))
	mux.HandleFunc("/web/kill", g.kill)
	png := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/png")
		_, _ = w.Write(iconPNG())
	}
	svg := func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "image/svg+xml")
		_, _ = w.Write([]byte(strings.TrimSpace(iconSVG)))
	}
	mux.HandleFunc("/icon.png", png)
	mux.HandleFunc("/favicon.png", png)
	mux.HandleFunc("/favicon.ico", png)
	mux.HandleFunc("/icon.svg", svg)
}

func (g *Gate) login(w http.ResponseWriter, r *http.Request) {
	message := ""
	status := http.StatusOK
	if r.Method == http.MethodPost {
		key := clientKey(r)
		if g.throttled(key) {
			message = "Too many failed login attempts. Try again in a minute."
			status = http.StatusTooManyRequests
		} else if err := r.ParseForm(); err == nil && auth.Match(r.FormValue("owner_token"), g.owner) {
			g.clear(key)
			token := g.issue()
			http.SetCookie(w, &http.Cookie{Name: cookieName, Value: token, HttpOnly: true, Secure: g.secure, SameSite: http.SameSiteLaxMode, Path: "/web"})
			http.Redirect(w, r, "/web", http.StatusSeeOther)
			return
		} else {
			g.fail(key)
			message = i18n.T("web.bad_password", nil)
			status = http.StatusUnauthorized
		}
	}
	extra := ""
	if message != "" {
		extra = "<p>" + html.EscapeString(message) + "</p>"
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write([]byte("<!doctype html><meta charset=utf-8><title>Gemini Hands</title><main><h1>Gemini Hands</h1>" + extra +
		"<p>" + html.EscapeString(i18n.T("web.hint", nil)) + " <code>gemini-hands password</code></p>" +
		"<form method=\"post\"><label>" + html.EscapeString(i18n.T("web.password", nil)) +
		" <input name=\"owner_token\" type=\"password\" autofocus required></label><button>" +
		html.EscapeString(i18n.T("web.enter", nil)) + "</button></form></main>"))
}

func (g *Gate) page(w http.ResponseWriter, r *http.Request) {
	if !g.allow(r) {
		http.Redirect(w, r, "/web/login", http.StatusSeeOther)
		return
	}
	var rows strings.Builder
	activity := g.rt.Activity()
	for i := len(activity) - 1; i >= 0; i-- {
		call := activity[i]
		mark := i18n.T("web.ok", nil)
		if call.IsError {
			mark = i18n.T("web.error", nil)
		}
		sid := call.SessionID
		if len(sid) > 12 {
			sid = sid[:12]
		}
		rows.WriteString("<tr><td>" + html.EscapeString(call.At) + "</td><td>" + html.EscapeString(sid) + "</td><td>" +
			html.EscapeString(call.Tool) + "</td><td><pre>" + html.EscapeString(call.Args) + "</pre></td><td>" +
			html.EscapeString(mark) + "</td><td><pre>" + html.EscapeString(call.Output) + "</pre></td></tr>")
	}
	if rows.Len() == 0 {
		rows.WriteString("<tr><td colspan=6>" + html.EscapeString(i18n.T("web.empty", nil)) + "</td></tr>")
	}
	var approvals strings.Builder
	for _, item := range g.rt.PendingApprovals() {
		sid := item.SessionID
		if len(sid) > 12 {
			sid = sid[:12]
		}
		approvals.WriteString("<div style='margin:8px 0;padding:8px;border:1px solid #d99;background:#fff8f8'><strong>" + html.EscapeString(item.ID) + "</strong> (" + html.EscapeString(sid) + ") — " +
			html.EscapeString(item.Reason) + "<pre style='margin:6px 0'>" + html.EscapeString(item.Command) + "</pre>" +
			"<form method='post' action='/web/approve' style='display:inline;margin-right:8px'><input type='hidden' name='approval_id' value='" + html.EscapeString(item.ID) +
			"'><button>" + html.EscapeString(i18n.T("web.approve", nil)) + "</button></form>" +
			"<form method='post' action='/web/deny' style='display:inline'><input type='hidden' name='approval_id' value='" + html.EscapeString(item.ID) +
			"'><button>" + html.EscapeString(i18n.T("web.deny", nil)) + "</button></form></div>")
	}
	pending := "<p>" + html.EscapeString(i18n.T("web.no_approvals", nil)) + "</p>"
	if approvals.Len() > 0 {
		pending = "<h2>" + html.EscapeString(i18n.T("web.approvals", nil)) + "</h2>" + approvals.String()
	}
	var kills strings.Builder
	for _, task := range g.rt.RunningTasks() {
		kills.WriteString("<form method='post' action='/web/kill'><input type='hidden' name='task_id' value='" + html.EscapeString(task.ID) +
			"'><button>" + html.EscapeString(i18n.T("web.stop", map[string]any{"task": task.ID})) + "</button> " + html.EscapeString(task.Command) + "</form>")
	}
	running := "<p>" + html.EscapeString(i18n.T("web.idle", nil)) + "</p>"
	if kills.Len() > 0 {
		running = kills.String()
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write([]byte("<!doctype html><meta charset=utf-8><title>Gemini Hands</title>" +
		"<style>body{font:14px sans-serif;margin:24px}table{border-collapse:collapse;width:100%}" +
		"td,th{border-bottom:1px solid #ddd;text-align:left;vertical-align:top;padding:6px}" +
		"pre{white-space:pre-wrap;margin:0;word-break:break-word}</style>" +
		"<h1>" + html.EscapeString(i18n.T("web.title", nil)) + "</h1>" + pending + running +
		"<table><tr><th>" + html.EscapeString(i18n.T("web.time", nil)) + "</th><th>" + html.EscapeString(i18n.T("web.session", nil)) +
		"</th><th>" + html.EscapeString(i18n.T("web.tool", nil)) + "</th><th>" + html.EscapeString(i18n.T("web.args", nil)) +
		"</th><th>" + html.EscapeString(i18n.T("web.result", nil)) + "</th><th>" + html.EscapeString(i18n.T("web.output", nil)) +
		"</th></tr>" + rows.String() + "</table>"))
}

func (g *Gate) decide(approve bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !g.allow(r) {
			http.Redirect(w, r, "/web/login", http.StatusSeeOther)
			return
		}
		_ = r.ParseForm()
		g.rt.DecideApproval(r.FormValue("approval_id"), approve)
		http.Redirect(w, r, "/web", http.StatusSeeOther)
	}
}

func (g *Gate) kill(w http.ResponseWriter, r *http.Request) {
	if !g.allow(r) {
		http.Redirect(w, r, "/web/login", http.StatusSeeOther)
		return
	}
	_ = r.ParseForm()
	id := r.FormValue("task_id")
	runtime.KillByID(g.rt, id)
	http.Redirect(w, r, "/web", http.StatusSeeOther)
}

func (g *Gate) allow(r *http.Request) bool {
	c, err := r.Cookie(cookieName)
	if err != nil || c.Value == "" {
		return false
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	exp, ok := g.sessions[c.Value]
	if !ok || exp.Before(time.Now()) {
		delete(g.sessions, c.Value)
		return false
	}
	return true
}

func (g *Gate) issue() string {
	g.mu.Lock()
	defer g.mu.Unlock()
	now := time.Now()
	for key, exp := range g.sessions {
		if exp.Before(now) {
			delete(g.sessions, key)
		}
	}
	for len(g.sessions) >= maxSessions {
		for key := range g.sessions {
			delete(g.sessions, key)
			break
		}
	}
	buf := make([]byte, 24)
	_, _ = rand.Read(buf)
	token := base64.RawURLEncoding.EncodeToString(buf)
	g.sessions[token] = now.Add(sessionTTL)
	return token
}

func (g *Gate) throttled(key string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.pruneFailures(key)
	return len(g.failures[key]) >= maxFailures
}

func (g *Gate) fail(key string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.pruneFailures(key)
	g.failures[key] = append(g.failures[key], time.Now())
}

func (g *Gate) clear(key string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	delete(g.failures, key)
}

func (g *Gate) pruneFailures(key string) {
	cutoff := time.Now().Add(-failureWindow)
	var kept []time.Time
	for _, stamp := range g.failures[key] {
		if stamp.After(cutoff) {
			kept = append(kept, stamp)
		}
	}
	if len(kept) == 0 {
		delete(g.failures, key)
	} else {
		g.failures[key] = kept
	}
	for len(g.failures) > maxTracked {
		for k := range g.failures {
			delete(g.failures, k)
			break
		}
	}
}

func clientKey(r *http.Request) string {
	host := r.RemoteAddr
	if i := strings.LastIndex(host, ":"); i >= 0 {
		host = host[:i]
	}
	host = strings.Trim(host, "[]")
	if host == "127.0.0.1" || host == "::1" || host == "testclient" {
		if cf := strings.TrimSpace(r.Header.Get("CF-Connecting-IP")); cf != "" {
			return cf
		}
		if fwd := strings.TrimSpace(r.Header.Get("X-Forwarded-For")); fwd != "" {
			parts := strings.Split(fwd, ",")
			return strings.TrimSpace(parts[len(parts)-1])
		}
	}
	if host == "" {
		return "unknown"
	}
	return host
}
