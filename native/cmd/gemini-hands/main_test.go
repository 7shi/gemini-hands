package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"os"
	"strings"
	"testing"

	"github.com/luckfu/gemini-hands/native/internal/i18n"
)

func TestDevNullIsNotATTY(t *testing.T) {
	file, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode()&os.ModeCharDevice == 0 {
		t.Fatal("/dev/null was not a character device; the old check would not have misfired")
	}
	if fileIsTerminal(file) {
		t.Fatal("/dev/null looked like a terminal")
	}
}

func TestStdioMCPConfigJSON(t *testing.T) {
	t.Setenv("GEMINI_HANDS_HOME", t.TempDir())

	raw := stdioMCPConfigJSON(stdioStartupOptions{
		Command:   "/usr/local/bin/gemini-hands",
		Workspace: "/work/demo",
	})
	var parsed map[string]map[string]map[string]any
	if err := json.Unmarshal([]byte(raw), &parsed); err != nil {
		t.Fatalf("invalid stdio config JSON: %v\n%s", err, raw)
	}
	entry := parsed["mcpServers"]["gemini-hands"]
	if entry["command"] != "/usr/local/bin/gemini-hands" {
		t.Fatalf("unexpected command: %#v", entry)
	}
	args, _ := entry["args"].([]any)
	if len(args) != 3 || args[0] != "stdio" || args[1] != "--workspace" || args[2] != "/work/demo" {
		t.Fatalf("unexpected default args: %#v", args)
	}

	rawCustom := stdioMCPConfigJSON(stdioStartupOptions{
		Command:        "",
		Workspace:      "/work/demo",
		HoldMs:         12000,
		DisableAudit:   true,
		DisableSandbox: true,
	})
	var custom map[string]map[string]map[string]any
	if err := json.Unmarshal([]byte(rawCustom), &custom); err != nil {
		t.Fatalf("invalid custom stdio config JSON: %v\n%s", err, rawCustom)
	}
	customEntry := custom["mcpServers"]["gemini-hands"]
	if customEntry["command"] != "gemini-hands" {
		t.Fatalf("expected fallback command name, got %#v", customEntry["command"])
	}
	customArgsText := rawCustom
	for _, flag := range []string{"--hold-ms", "12000", "--no-audit-log", "--no-sandbox"} {
		if !strings.Contains(customArgsText, flag) {
			t.Fatalf("expected flag %q in %s", flag, customArgsText)
		}
	}

	roRaw := stdioMCPConfigJSON(stdioStartupOptions{
		Command:   "gemini-hands",
		Workspace: "/work/demo",
		SandboxRO: []string{"/opt/cfg", "/home/me/.npmrc"},
	})
	for _, want := range []string{"--sandbox-ro", "/opt/cfg", "/home/me/.npmrc"} {
		if !strings.Contains(roRaw, want) {
			t.Fatalf("expected %q in %s", want, roRaw)
		}
	}
	if strings.Contains(stdioMCPConfigJSON(stdioStartupOptions{
		Command:        "gemini-hands",
		Workspace:      "/work/demo",
		DisableSandbox: true,
		SandboxRO:      []string{"/opt/cfg"},
	}), "--sandbox-ro") {
		t.Fatalf("--sandbox-ro should be omitted when --no-sandbox is set")
	}

	summary := formatStdioStartup(stdioStartupOptions{
		Command:     "gemini-hands",
		Workspace:   "/work/demo",
		AuditPath:   "/tmp/audit.jsonl",
		SandboxMode: "seatbelt",
		SandboxRO:   []string{"/opt/cfg"},
	})
	for _, want := range []string{"Workspace: /work/demo", "Sandbox:   seatbelt", "Sandbox RO: /opt/cfg", "Audit log: /tmp/audit.jsonl", `"mcpServers"`, `"gemini-hands"`, "--audit-log"} {
		if !strings.Contains(summary, want) {
			t.Fatalf("missing %q in stdio startup summary:\n%s", want, summary)
		}
	}

	t.Setenv("GEMINI_HANDS_SANDBOX_RO", strings.Join([]string{"/env/one", "/env/two"}, string(os.PathListSeparator)))
	mergedRO := resolveSandboxRO([]string{"/flag/one"})
	if len(mergedRO) != 3 || mergedRO[0] != "/env/one" || mergedRO[1] != "/env/two" || mergedRO[2] != "/flag/one" {
		t.Fatalf("unexpected resolveSandboxRO: %#v", mergedRO)
	}
}

func TestHTTPMCPConfigJSON(t *testing.T) {
	raw := httpMCPConfigJSON("http://127.0.0.1:7676/mcp")
	var parsed map[string]map[string]map[string]string
	if err := json.Unmarshal([]byte(raw), &parsed); err != nil {
		t.Fatalf("invalid http config JSON: %v\n%s", err, raw)
	}
	if parsed["mcpServers"]["gemini-hands"]["url"] != "http://127.0.0.1:7676/mcp" {
		t.Fatalf("unexpected http config: %#v", parsed)
	}
	summary := formatHTTPStartupConfig("/work/demo", "none", "", "https://example.ts.net/mcp")
	for _, want := range []string{"Workspace: /work/demo", "Sandbox:   none", "Audit log: disabled", "https://example.ts.net/mcp", `"mcpServers"`} {
		if !strings.Contains(summary, want) {
			t.Fatalf("missing %q in http startup summary:\n%s", want, summary)
		}
	}
}

func TestHelpOutputsAreComplete(t *testing.T) {
	for _, lang := range []string{"en", "zh"} {
		help := i18n.TLang(lang, "cli.help", nil)
		for _, want := range []string{"stdio", "--workspace", "GEMINI_HANDS_NO_SANDBOX", "mcpServers"} {
			if !strings.Contains(help, want) {
				t.Fatalf("cli.help (%s) missing %q:\n%s", lang, want, help)
			}
		}
	}

	var stdioBuf bytes.Buffer
	stdioFS, _ := newStdioFlagSet(&stdioBuf)
	if err := stdioFS.Parse([]string{"-h"}); !errors.Is(err, flag.ErrHelp) {
		t.Fatalf("expected flag.ErrHelp for stdio -h, got %v", err)
	}
	stdioOut := stdioBuf.String()
	for _, want := range []string{"Usage: gemini-hands stdio", "GEMINI_HANDS_NO_SANDBOX", "mcpServers"} {
		if !strings.Contains(stdioOut, want) {
			t.Fatalf("stdio -h missing %q:\n%s", want, stdioOut)
		}
	}

	var serveBuf bytes.Buffer
	serveFS, _ := newServeFlagSet(&serveBuf)
	serveFS.VisitAll(func(f *flag.Flag) {
		if strings.TrimSpace(f.Usage) == "" {
			t.Fatalf("serve flag -%s has empty usage", f.Name)
		}
	})
	if err := serveFS.Parse([]string{"-h"}); !errors.Is(err, flag.ErrHelp) {
		t.Fatalf("expected flag.ErrHelp for serve -h, got %v", err)
	}
	if !strings.Contains(serveBuf.String(), "Usage: gemini-hands serve") {
		t.Fatalf("serve -h missing usage:\n%s", serveBuf.String())
	}

	var helpBuf bytes.Buffer
	if code := runHelp([]string{"stdio"}, &helpBuf); code != 0 || !strings.Contains(helpBuf.String(), "Usage: gemini-hands stdio") {
		t.Fatalf("runHelp stdio failed: code=%d out=%s", code, helpBuf.String())
	}
	helpBuf.Reset()
	if code := runHelp([]string{"serve"}, &helpBuf); code != 0 || !strings.Contains(helpBuf.String(), "Usage: gemini-hands serve") {
		t.Fatalf("runHelp serve failed: code=%d out=%s", code, helpBuf.String())
	}
}
