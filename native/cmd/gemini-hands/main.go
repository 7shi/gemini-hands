package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"golang.org/x/term"

	"github.com/luckfu/gemini-hands/native/internal/auth"
	"github.com/luckfu/gemini-hands/native/internal/codemode"
	"github.com/luckfu/gemini-hands/native/internal/config"
	"github.com/luckfu/gemini-hands/native/internal/doctor"
	"github.com/luckfu/gemini-hands/native/internal/i18n"
	"github.com/luckfu/gemini-hands/native/internal/instance"
	"github.com/luckfu/gemini-hands/native/internal/runtime"
	"github.com/luckfu/gemini-hands/native/internal/server"
	"github.com/luckfu/gemini-hands/native/internal/setup"
	"github.com/luckfu/gemini-hands/native/internal/tui"
	"github.com/luckfu/gemini-hands/native/internal/tunnel"
	"github.com/luckfu/gemini-hands/native/internal/version"
)

func main() {
	if codemode.IsWorker(os.Args[1:]) {
		codemode.RunWorker()
		return
	}
	i18n.Activate()
	if len(os.Args) < 2 {
		if !isTTY() {
			usage(os.Stderr)
			os.Exit(2)
		}
		os.Exit(runTUI(false, false, resolveAuditLog("", false)))
	}
	switch os.Args[1] {
	case "stdio":
		os.Exit(runStdio(os.Args[2:]))
	case "serve":
		os.Exit(runServe(os.Args[2:]))
	case "setup":
		os.Exit(runTUI(true, false, resolveAuditLog("", false)))
	case "init":
		os.Exit(runInit(os.Args[2:]))
	case "doctor", "status":
		code, text := doctor.Report()
		fmt.Println(text)
		os.Exit(code)
	case "password":
		os.Exit(runPassword())
	case "url":
		os.Exit(runURL())
	case "stop":
		os.Exit(runStop())
	case "config":
		os.Exit(runConfig(os.Args[2:]))
	case "version", "--version", "-version":
		fmt.Printf("gemini-hands native %s\n", version.Version)
	case "help", "--help", "-h":
		os.Exit(runHelp(os.Args[2:], os.Stdout))
	default:
		fmt.Println(i18n.T("cli.help", nil))
		os.Exit(2)
	}
}

func runHelp(args []string, out io.Writer) int {
	if len(args) > 0 {
		switch args[0] {
		case "stdio":
			fs, _ := newStdioFlagSet(out)
			fs.Usage()
			return 0
		case "serve":
			fs, _ := newServeFlagSet(out)
			fs.Usage()
			return 0
		case "init":
			_ = runInitWithOutput([]string{"-h"}, out)
			return 0
		case "config":
			fmt.Fprintln(out, "Usage: gemini-hands config [show|path|set <key=value ...>]")
			fmt.Fprintln(out, "Examples:")
			fmt.Fprintln(out, "  gemini-hands config show")
			fmt.Fprintln(out, "  gemini-hands config path")
			fmt.Fprintln(out, "  gemini-hands config set workspace=~/project language=zh")
			return 0
		}
	}
	fmt.Fprintln(out, i18n.T("cli.help", nil))
	return 0
}

func usage(out *os.File) { fmt.Fprintln(out, i18n.T("cli.help", nil)) }

func isTTY() bool {
	return fileIsTerminal(os.Stdin)
}

// fileIsTerminal matches Python sys.stdin.isatty. /dev/null is a character
// device, so a ModeCharDevice check would treat it as a terminal and the
// setup UI would then fail.
func fileIsTerminal(f *os.File) bool {
	return f != nil && term.IsTerminal(int(f.Fd()))
}

func runTUI(edit, startIfSaved bool, auditPath string) int {
	var existing *config.Config
	if cfg, err := config.Load(); err == nil {
		existing = &cfg
		i18n.ApplyConfig(cfg.Language)
	}
	result, err := tui.Run(existing, edit, os.Stdin, os.Stdout)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if result == nil {
		return 0
	}
	i18n.ApplyConfig(result.Config.Language)
	fmt.Println(i18n.T("cli.written", map[string]any{"path": result.Path}))
	fmt.Println(strings.Join(setup.ClientLines(result.Config), "\n"))
	fmt.Println(i18n.T("cli.password_label", map[string]any{"token": result.Token}))
	if result.Start || startIfSaved {
		return serveConfig(result.Config, auditPath, false, resolveSandboxRO(nil))
	}
	return 0
}

func runInit(args []string) int {
	return runInitWithOutput(args, os.Stderr)
}

func runInitWithOutput(args []string, out io.Writer) int {
	fs := flag.NewFlagSet("init", flag.ContinueOnError)
	fs.SetOutput(out)
	connect := fs.String("connect", "", "Connection mode: local, tailscale, cloudflare, or public")
	public := fs.String("public-url", "", "Public https origin (required for public mode)")
	port := fs.Int("port", config.DefaultPort, "HTTP listen port")
	host := fs.String("listen-host", "", "HTTP listen address")
	workspace := fs.String("workspace", "~", "Workspace directory bound to this server")
	language := fs.String("language", "", "UI/CLI language: en or zh")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if *connect == "" {
		fmt.Fprintln(os.Stderr, "init requires --connect")
		return 2
	}
	cfg, err := setup.FromForm(*connect, fmt.Sprint(*port), *public, *workspace, *language, config.DefaultHold)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if *host != "" {
		cfg.ListenHost = *host
	}
	path, err := config.Write(cfg)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	i18n.ApplyConfig(cfg.Language)
	token, created, err := auth.EnsureOwnerToken()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	fmt.Println(i18n.T("cli.written", map[string]any{"path": path}))
	fmt.Println(strings.Join(setup.ClientLines(cfg), "\n"))
	fmt.Println(i18n.T("cli.password_label", map[string]any{"token": token}))
	if !created {
		fmt.Println(i18n.T("cli.password_reused", nil))
	}
	return 0
}

func runPassword() int {
	if cfg, err := config.Load(); err == nil {
		i18n.ApplyConfig(cfg.Language)
	}
	token, created, err := auth.EnsureOwnerToken()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if created {
		fmt.Println(i18n.T("cli.password_new", nil))
	}
	fmt.Println(token)
	if auth.CopyToClipboard(token) {
		fmt.Fprintln(os.Stderr, i18n.T("cli.password_copied", nil))
	} else {
		fmt.Fprintln(os.Stderr, i18n.T("cli.password_paste", nil))
	}
	return 0
}

func runURL() int {
	cfg, err := config.Load()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	i18n.ApplyConfig(cfg.Language)
	endpoint := config.ResolveEndpoint(cfg)
	urls := endpoint.MCPURLs
	if live := instance.Find(&cfg); live != nil && len(live.MCPURLs) > 0 {
		urls = live.MCPURLs
	}
	var public []string
	for _, url := range urls {
		if strings.HasPrefix(url, "https://") {
			public = append(public, url)
		}
	}
	if len(public) > 0 {
		fmt.Println(public[len(public)-1])
		return 0
	}
	if len(urls) > 0 {
		fmt.Println(urls[0])
	}
	if cfg.Connect != "local" {
		fmt.Fprintln(os.Stderr, i18n.T("cli.url_after_start", nil))
	}
	return 0
}

func runStop() int {
	var cfg *config.Config
	if loaded, err := config.Load(); err == nil {
		cfg = &loaded
		i18n.ApplyConfig(loaded.Language)
	}
	live := instance.Stop(cfg)
	if live == nil {
		fmt.Println(i18n.T("cli.not_running", nil))
		return 0
	}
	fmt.Println(i18n.T("cli.stopped", map[string]any{"pid": live.PID, "host": live.ListenHost, "port": live.ListenPort}))
	return 0
}

func runConfig(args []string) int {
	action := "show"
	rest := args
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		action = args[0]
		rest = args[1:]
	}
	switch action {
	case "path":
		fmt.Println(config.Path())
		return 0
	case "show", "":
		cfg, err := config.Load()
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		i18n.ApplyConfig(cfg.Language)
		fmt.Println(i18n.T("cli.config_file", map[string]any{"path": config.Path()}))
		fmt.Println(strings.Join(setup.ClientLines(cfg), "\n"))
		fmt.Println(pretty(cfg))
		if live := instance.Find(&cfg); live != nil {
			fmt.Println()
			fmt.Println(instance.Format(*live))
		}
		return 0
	case "set":
		return runConfigSet(rest)
	default:
		fmt.Fprintln(os.Stderr, i18n.T("cli.config_usage", nil))
		return 1
	}
}

func runConfigSet(args []string) int {
	fs := flag.NewFlagSet("set", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	connect := fs.String("connect", "", "")
	public := fs.String("public-url", "", "")
	port := fs.Int("port", 0, "")
	host := fs.String("listen-host", "", "")
	workspace := fs.String("workspace", "", "")
	hold := fs.Int("hold-ms", 0, "")
	language := fs.String("language", "", "")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	updates, err := config.ParseSetPairs(fs.Args())
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if *connect != "" {
		updates["connect"] = *connect
	}
	if fs.Lookup("public-url") != nil && publicSet(args) {
		if *public == "" {
			updates["publicBaseUrl"] = nil
		} else {
			updates["publicBaseUrl"] = *public
		}
	}
	if *port != 0 {
		updates["listenPort"] = *port
	}
	if *workspace != "" {
		updates["workspace"] = *workspace
	}
	if publicSetHost(args) {
		if *host == "" {
			updates["listenHost"] = nil
		} else {
			updates["listenHost"] = *host
		}
	}
	if *hold != 0 {
		updates["holdMs"] = *hold
	}
	if *language != "" {
		updates["language"] = *language
	}
	if len(updates) == 0 {
		fmt.Fprintln(os.Stderr, i18n.T("cli.no_set_items", nil))
		return 1
	}
	cfg, err := config.Load()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	next, err := config.ApplyUpdates(cfg, updates)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	path, err := config.Write(next)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	i18n.ApplyConfig(next.Language)
	fmt.Println(i18n.T("cli.written", map[string]any{"path": path}))
	fmt.Println(strings.Join(setup.ClientLines(next), "\n"))
	return 0
}

func publicSet(args []string) bool {
	for _, arg := range args {
		if arg == "--public-url" || strings.HasPrefix(arg, "--public-url=") {
			return true
		}
	}
	return false
}

func publicSetHost(args []string) bool {
	for _, arg := range args {
		if arg == "--listen-host" || strings.HasPrefix(arg, "--listen-host=") {
			return true
		}
	}
	return false
}

type stringSliceFlag []string

func (s *stringSliceFlag) String() string { return strings.Join(*s, ",") }
func (s *stringSliceFlag) Set(val string) error {
	if trimmed := strings.TrimSpace(val); trimmed != "" {
		*s = append(*s, trimmed)
	}
	return nil
}

type stdioFlags struct {
	workspace  *string
	hold       *int
	auditLog   *string
	noAuditLog *bool
	noSandbox  *bool
	sandboxRO  stringSliceFlag
}

func newStdioFlagSet(out io.Writer) (*flag.FlagSet, *stdioFlags) {
	fs := flag.NewFlagSet("stdio", flag.ContinueOnError)
	fs.SetOutput(out)
	fl := &stdioFlags{
		workspace:  fs.String("workspace", "", "Workspace directory bound to this stdio server (default from config.json or ~)"),
		hold:       fs.Int("hold-ms", 0, "Wait milliseconds before returning a background task id (default 45000)"),
		auditLog:   fs.String("audit-log", "", "JSONL audit log path, or off/none to disable (default ~/.gemini-hands/audit.jsonl)"),
		noAuditLog: fs.Bool("no-audit-log", false, "Disable JSONL audit logging"),
		noSandbox:  fs.Bool("no-sandbox", false, "Disable OS sandbox (macOS Seatbelt / Linux bwrap) for run_command"),
	}
	fs.Var(&fl.sandboxRO, "sandbox-ro", "Extra host path allowed read-only inside the sandbox (repeatable)")
	fs.Usage = func() {
		fmt.Fprintln(out, "Usage: gemini-hands stdio [flags]")
		fmt.Fprintln(out, "")
		fmt.Fprintln(out, "Start the MCP server over stdin/stdout for Gemini Desktop or local MCP clients.")
		fmt.Fprintln(out, "Each server process binds a single workspace, exposes its AGENTS.md / CLAUDE.md and")
		fmt.Fprintln(out, ".agents/skills in MCP instructions, and isolates run_command with OS sandboxing")
		fmt.Fprintln(out, "(macOS Seatbelt or Linux bwrap with virtual $HOME and /tmp; degrades safely if nested/unavailable).")
		fmt.Fprintln(out, "")
		fmt.Fprintln(out, "Flags:")
		fs.PrintDefaults()
		fmt.Fprintln(out, "")
		fmt.Fprintln(out, "Environment variables:")
		fmt.Fprintln(out, "  GEMINI_HANDS_HOME             Override config & default audit directory (~/.gemini-hands)")
		fmt.Fprintln(out, "  GEMINI_HANDS_AUDIT_LOG        Override audit log path, or off/none to disable")
		fmt.Fprintln(out, "  GEMINI_HANDS_NO_SANDBOX=1     Disable OS sandbox; use static Confirm guard")
		fmt.Fprintln(out, "  GEMINI_HANDS_SANDBOX_RO       Extra read-only host paths for sandbox (OS path-list separated)")
		fmt.Fprintln(out, "  GEMINI_HANDS_NO_LOGIN_PATH=1  Skip probing macOS/Unix login shell PATH")
		fmt.Fprintln(out, "")
		fmt.Fprintln(out, "Example mcpServers entry:")
		fmt.Fprintln(out, stdioMCPConfigJSON(stdioStartupOptions{
			Command:   "gemini-hands",
			Workspace: "/abs/path/to/project",
		}))
	}
	return fs, fl
}

type serveFlags struct {
	workspace  *string
	hold       *int
	port       *int
	host       *string
	stdio      *bool
	setupUI    *bool
	auditLog   *string
	noAuditLog *bool
	noSandbox  *bool
	sandboxRO  stringSliceFlag
}

func newServeFlagSet(out io.Writer) (*flag.FlagSet, *serveFlags) {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	fs.SetOutput(out)
	fl := &serveFlags{
		workspace:  fs.String("workspace", "", "Workspace directory bound to this server (default from config.json or ~)"),
		hold:       fs.Int("hold-ms", 0, "Wait milliseconds before returning a background task id (default 45000)"),
		port:       fs.Int("port", 0, "HTTP listen port (default 7676)"),
		host:       fs.String("listen-host", "", "HTTP listen host address (default from config.json)"),
		stdio:      fs.Bool("stdio", false, "Run MCP over stdin/stdout instead of HTTP (same as 'gemini-hands stdio')"),
		setupUI:    fs.Bool("setup", false, "Open interactive setup TUI before starting"),
		auditLog:   fs.String("audit-log", "", "JSONL audit log path, or off/none to disable (default ~/.gemini-hands/audit.jsonl)"),
		noAuditLog: fs.Bool("no-audit-log", false, "Disable JSONL audit logging"),
		noSandbox:  fs.Bool("no-sandbox", false, "Disable OS sandbox (macOS Seatbelt / Linux bwrap) for run_command"),
	}
	fs.Var(&fl.sandboxRO, "sandbox-ro", "Extra host path allowed read-only inside the sandbox (repeatable)")
	fs.Usage = func() {
		fmt.Fprintln(out, "Usage: gemini-hands serve [flags]")
		fmt.Fprintln(out, "")
		fmt.Fprintln(out, "Start the MCP HTTP server from ~/.gemini-hands/config.json (or pass --stdio).")
		fmt.Fprintln(out, "")
		fmt.Fprintln(out, "Flags:")
		fs.PrintDefaults()
		fmt.Fprintln(out, "")
		fmt.Fprintln(out, "Examples:")
		fmt.Fprintln(out, "  gemini-hands serve --workspace /abs/path/to/project --port 7676")
		fmt.Fprintln(out, "  gemini-hands serve --stdio --workspace /abs/path/to/project")
	}
	return fs, fl
}

func runStdio(args []string) int {
	fs, fl := newStdioFlagSet(os.Stderr)
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	cfg, code := resolve(*fl.workspace, *fl.hold, 0)
	if code != 0 {
		return code
	}
	auditPath := resolveAuditLog(*fl.auditLog, *fl.noAuditLog)
	return serveStdio(cfg, auditPath, *fl.noSandbox, resolveSandboxRO(fl.sandboxRO))
}

func runServe(args []string) int {
	fs, fl := newServeFlagSet(os.Stderr)
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	auditPath := resolveAuditLog(*fl.auditLog, *fl.noAuditLog)
	sandboxRO := resolveSandboxRO(fl.sandboxRO)
	if *fl.stdio {
		cfg, code := resolve(*fl.workspace, *fl.hold, 0)
		if code != 0 {
			return code
		}
		return serveStdio(cfg, auditPath, *fl.noSandbox, sandboxRO)
	}
	if *fl.setupUI {
		return runTUI(true, true, auditPath)
	}
	cfg, err := config.Load()
	if errors.Is(err, config.ErrNotFound) {
		if !isTTY() {
			fmt.Fprintln(os.Stderr, i18n.T("err.no_config", map[string]any{"path": config.Path()}))
			return 1
		}
		return runTUI(false, true, auditPath)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if *fl.workspace != "" {
		expanded, err := config.ExpandWorkspace(*fl.workspace)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		cfg.Workspace = expanded
	}
	if *fl.hold != 0 {
		cfg.HoldMs = *fl.hold
	}
	if *fl.port != 0 {
		cfg.ListenPort = *fl.port
	}
	if *fl.host != "" {
		cfg.ListenHost = *fl.host
	}
	return serveConfig(cfg, auditPath, *fl.noSandbox, sandboxRO)
}

func serveConfig(cfg config.Config, auditPath string, disableSandbox bool, sandboxRO []string) int {
	i18n.ApplyConfig(cfg.Language)
	if live := instance.Find(&cfg); live != nil {
		fmt.Println(instance.Format(*live))
		printPassword()
		return 0
	}
	if tunnel.NeedsFunnel(cfg) {
		fmt.Println(i18n.T("cli.opening_funnel", nil))
	} else if tunnel.NeedsAutoTunnel(cfg) {
		fmt.Println(i18n.T("cli.opening_tunnel", nil))
	}
	next, handle, err := tunnel.Prepare(cfg)
	if err != nil {
		if already, ok := err.(*instance.AlreadyRunning); ok {
			fmt.Println(already.Error())
			printPassword()
			return 0
		}
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	cfg = next
	if err := instance.Record(cfg); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer instance.Clear(false)
	endpoint := config.ResolveEndpoint(cfg)
	rt := runtime.New(cfg.HoldMs, cfg.Workspace)
	if disableSandbox {
		rt.SetSandbox(false)
	}
	if len(sandboxRO) > 0 {
		rt.SetSandboxReadOnly(sandboxRO)
	}
	if auditPath != "" {
		rt.SetAuditLog(auditPath)
	}
	mcpURL := fmt.Sprintf("http://127.0.0.1:%d/mcp", endpoint.ListenPort)
	if len(endpoint.MCPURLs) > 0 {
		mcpURL = endpoint.MCPURLs[len(endpoint.MCPURLs)-1]
	}
	fmt.Println(i18n.T("cli.listening", map[string]any{"host": endpoint.ListenHost, "port": endpoint.ListenPort}))
	fmt.Println(strings.Join(setup.ClientLines(cfg), "\n"))
	printPassword()
	fmt.Println(formatHTTPStartupConfig(rt.Root(), rt.SandboxMode(), auditPath, mcpURL, rt.SandboxReadOnly()...))
	owner, _ := auth.LoadOwnerToken()
	handler := server.HandlerWith(rt, server.Options{
		Connect: cfg.Connect, PublicBase: cfg.PublicBaseURL, ListenHost: endpoint.ListenHost,
		ListenPort: endpoint.ListenPort, OwnerToken: owner, Workspace: cfg.Workspace,
	})
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	if handle != nil {
		defer handle.Close()
	}
	if err := server.Listen(ctx, rt, handler, endpoint.ListenHost, endpoint.ListenPort); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return 0
}

func serveStdio(cfg config.Config, auditPath string, disableSandbox bool, sandboxRO []string) int {
	i18n.ApplyConfig(cfg.Language)
	rt := runtime.New(cfg.HoldMs, cfg.Workspace)
	if disableSandbox {
		rt.SetSandbox(false)
	}
	if len(sandboxRO) > 0 {
		rt.SetSandboxReadOnly(sandboxRO)
	}
	if auditPath != "" {
		rt.SetAuditLog(auditPath)
	}
	fmt.Fprintln(os.Stderr, formatStdioStartup(stdioStartupOptions{
		Command:        resolvedBinaryPath(),
		Workspace:      rt.Root(),
		HoldMs:         cfg.HoldMs,
		AuditPath:      auditPath,
		DisableAudit:   auditPath == "",
		DisableSandbox: disableSandbox,
		SandboxMode:    rt.SandboxMode(),
		SandboxRO:      rt.SandboxReadOnly(),
	}))
	mcpServer := server.New(rt, true, "", 0)
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	err := mcpServer.Run(ctx, &mcp.StdioTransport{})
	rt.KillAll()
	if err != nil && !errors.Is(err, context.Canceled) {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return 0
}

func resolveSandboxRO(flagValues []string) []string {
	var merged []string
	if env := strings.TrimSpace(os.Getenv("GEMINI_HANDS_SANDBOX_RO")); env != "" {
		for _, item := range filepath.SplitList(env) {
			if t := strings.TrimSpace(item); t != "" {
				merged = append(merged, t)
			}
		}
	}
	for _, item := range flagValues {
		if t := strings.TrimSpace(item); t != "" {
			merged = append(merged, t)
		}
	}
	return merged
}

func resolveAuditLog(flagPath string, disable bool) string {
	if disable {
		return ""
	}
	val := strings.TrimSpace(flagPath)
	if val == "" {
		val = strings.TrimSpace(os.Getenv("GEMINI_HANDS_AUDIT_LOG"))
	}
	if val != "" {
		switch strings.ToLower(val) {
		case "off", "none", "false", "0":
			return ""
		default:
			return val
		}
	}
	return filepath.Join(config.Dir(), "audit.jsonl")
}

func resolve(workspace string, hold, port int) (config.Config, int) {
	cfg, err := config.Load()
	if errors.Is(err, config.ErrNotFound) {
		cfg, err = config.Defaults()
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return config.Config{}, 1
	}
	if workspace != "" {
		expanded, err := config.ExpandWorkspace(workspace)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return config.Config{}, 1
		}
		cfg.Workspace = expanded
	}
	if hold != 0 {
		cfg.HoldMs = hold
	}
	if port != 0 {
		cfg.ListenPort = port
	}
	if cfg.ListenPort == 0 {
		cfg.ListenPort = config.DefaultPort
	}
	return cfg, 0
}

func printPassword() {
	token, err := auth.LoadOwnerToken()
	if err != nil {
		return
	}
	fmt.Println(i18n.T("cli.password_label", map[string]any{"token": token}))
	fmt.Println(i18n.T("cli.password_hint", nil))
}

func pretty(cfg config.Config) string {
	return fmt.Sprintf("{\n  \"connect\": %q,\n  \"listenPort\": %d,\n  \"workspace\": %q,\n  \"language\": %q\n}", cfg.Connect, cfg.ListenPort, cfg.Workspace, cfg.Language)
}
