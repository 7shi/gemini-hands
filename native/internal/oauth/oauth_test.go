package oauth

import (
	"net/url"
	"testing"
)

func TestRedirectAndApproval(t *testing.T) {
	if !RedirectAllowed("https://oauth-redirect.googleusercontent.com/r/user_bound_custom-mcp") {
		t.Fatal("google redirect")
	}
	if RedirectAllowed("https://evil.example/callback") || RedirectAllowed("javascript://localhost/%0aalert(1)") {
		t.Fatal("bad redirect accepted")
	}
	p := New("owner-password-ok", "https://space.example", "", []string{"https://space.example/mcp"})
	client, err := p.Register(Client{ID: "gemini", Name: "gemini", Redirects: []string{"https://gemini.google.com/callback"}})
	if err != nil {
		t.Fatal(err)
	}
	pageURL, err := p.Authorize(client, "https://gemini.google.com/callback", "challenge", "https://space.example/mcp", "st", nil)
	if err != nil {
		t.Fatal(err)
	}
	txn := pageURL[len(pageURL)-len(mustQuery(pageURL, "txn"))-4:]
	// parse properly
	parsed, _ := url.Parse(pageURL)
	txn = parsed.Query().Get("txn")
	if !contains(p.ApprovalPage(txn, ""), "gemini") {
		t.Fatal("page missing client")
	}
	if _, err := p.Approve(txn, "nope"); err == nil {
		t.Fatal("wrong password issued a code")
	}
}

func TestApproveIssuesCode(t *testing.T) {
	p := New("owner-password-ok", "https://space.example", "", []string{"https://space.example/mcp"})
	client, err := p.Register(Client{ID: "gemini", Redirects: []string{"https://gemini.google.com/callback"}})
	if err != nil {
		t.Fatal(err)
	}
	pageURL, err := p.Authorize(client, "https://gemini.google.com/callback", "", "https://space.example/mcp", "xyz", nil)
	if err != nil {
		t.Fatal(err)
	}
	parsed, _ := url.Parse(pageURL)
	target, err := p.Approve(parsed.Query().Get("txn"), "owner-password-ok")
	if err != nil {
		t.Fatal(err)
	}
	back, _ := url.Parse(target)
	if back.Query().Get("code") == "" || back.Query().Get("state") != "xyz" {
		t.Fatalf("redirect %s", target)
	}
}

func contains(s, part string) bool {
	return len(s) >= len(part) && (part == "" || (len(s) > 0 && (func() bool { return stringIndex(s, part) >= 0 })()))
}

func stringIndex(s, part string) int {
	for i := 0; i+len(part) <= len(s); i++ {
		if s[i:i+len(part)] == part {
			return i
		}
	}
	return -1
}

func mustQuery(raw, key string) string {
	parsed, _ := url.Parse(raw)
	return parsed.Query().Get(key)
}
