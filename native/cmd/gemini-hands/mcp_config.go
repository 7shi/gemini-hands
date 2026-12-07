package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/luckfu/gemini-hands/native/internal/config"
	"github.com/luckfu/gemini-hands/native/internal/i18n"
)

type stdioStartupOptions struct {
	Command        string
	Workspace      string
	HoldMs         int
	AuditPath      string
	DisableAudit   bool
	DisableSandbox bool
	SandboxMode    string
	SandboxRO      []string
}

func resolvedBinaryPath() string {
	exe, err := os.Executable()
	if err != nil || strings.TrimSpace(exe) == "" {
		return "gemini-hands"
	}
	return filepath.Clean(exe)
}

func stdioMCPConfigJSON(opts stdioStartupOptions) string {
	cmd := strings.TrimSpace(opts.Command)
	if cmd == "" {
		cmd = "gemini-hands"
	}
	args := []string{"stdio", "--workspace", opts.Workspace}
	if opts.HoldMs > 0 && opts.HoldMs != config.DefaultHold {
		args = append(args, "--hold-ms", strconv.Itoa(opts.HoldMs))
	}
	defaultAudit := filepath.Join(config.Dir(), "audit.jsonl")
	if opts.DisableAudit {
		args = append(args, "--no-audit-log")
	} else if opts.AuditPath != "" && opts.AuditPath != defaultAudit {
		args = append(args, "--audit-log", opts.AuditPath)
	}
	if opts.DisableSandbox {
		args = append(args, "--no-sandbox")
	} else {
		for _, ro := range opts.SandboxRO {
			if strings.TrimSpace(ro) != "" {
				args = append(args, "--sandbox-ro", ro)
			}
		}
	}
	payload := map[string]any{
		"mcpServers": map[string]any{
			"gemini-hands": map[string]any{
				"command": cmd,
				"args":    args,
			},
		},
	}
	return marshalPrettyJSON(payload)
}

func httpMCPConfigJSON(mcpURL string) string {
	payload := map[string]any{
		"mcpServers": map[string]any{
			"gemini-hands": map[string]any{
				"url": mcpURL,
			},
		},
	}
	return marshalPrettyJSON(payload)
}

func httpMCPConfigWithBearerJSON(mcpURL, bearerToken string) string {
	if strings.TrimSpace(bearerToken) == "" {
		return httpMCPConfigJSON(mcpURL)
	}
	payload := map[string]any{
		"mcpServers": map[string]any{
			"gemini-hands": map[string]any{
				"url": mcpURL,
				"headers": map[string]any{
					"Authorization": "Bearer " + bearerToken,
				},
			},
		},
	}
	return marshalPrettyJSON(payload)
}

func formatStdioStartup(opts stdioStartupOptions) string {
	auditLabel := opts.AuditPath
	if auditLabel == "" {
		auditLabel = "disabled"
	}
	mode := opts.SandboxMode
	if mode == "" {
		mode = "none"
	}
	var b strings.Builder
	b.WriteString(i18n.T("cli.stdio_started", nil))
	b.WriteByte('\n')
	fmt.Fprintf(&b, "Workspace: %s\n", opts.Workspace)
	fmt.Fprintf(&b, "Sandbox:   %s\n", mode)
	if len(opts.SandboxRO) > 0 {
		fmt.Fprintf(&b, "Sandbox RO: %s\n", strings.Join(opts.SandboxRO, ", "))
	}
	fmt.Fprintf(&b, "Audit log: %s\n", auditLabel)
	b.WriteString("MCP service config (mcpServers):\n")
	b.WriteString(stdioMCPConfigJSON(opts))
	return b.String()
}

func formatHTTPStartupConfig(workspace, sandboxMode, auditPath, mcpURL string, sandboxRO ...string) string {
	auditLabel := auditPath
	if auditLabel == "" {
		auditLabel = "disabled"
	}
	if sandboxMode == "" {
		sandboxMode = "none"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Workspace: %s\n", workspace)
	fmt.Fprintf(&b, "Sandbox:   %s\n", sandboxMode)
	if len(sandboxRO) > 0 {
		fmt.Fprintf(&b, "Sandbox RO: %s\n", strings.Join(sandboxRO, ", "))
	}
	fmt.Fprintf(&b, "Audit log: %s\n", auditLabel)
	b.WriteString("MCP service config (mcpServers):\n")
	b.WriteString(httpMCPConfigJSON(mcpURL))
	return b.String()
}

func marshalPrettyJSON(v any) string {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		return "{}"
	}
	return strings.TrimRight(buf.String(), "\n")
}
