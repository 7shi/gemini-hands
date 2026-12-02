package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/modelcontextprotocol/go-sdk/mcp"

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
		os.Exit(runTUI(false, false))
	}
	switch os.Args[1] {
	case "stdio":
		os.Exit(runStdio(os.Args[2:]))
	case "serve":
		os.Exit(runServe(os.Args[2:]))
	case "setup":
		os.Exit(runTUI(true, false))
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
		fmt.Println(i18n.T("cli.help", nil))
	default:
		fmt.Println(i18n.T("cli.help", nil))
		os.Exit(2)
	}
}

func usage(out *os.File) { fmt.Fprintln(out, i18n.T("cli.help", nil)) }

func isTTY() bool {
	info, err := os.Stdin.Stat()
	return err == nil && info.Mode()&os.ModeCharDevice != 0
}

func runTUI(edit, startIfSaved bool) int {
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
		return serveConfig(result.Config)
	}
	return 0
}

func runInit(args []string) int {
	fs := flag.NewFlagSet("init", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	connect := fs.String("connect", "", "local, tailscale, cloudflare, or public")
	public := fs.String("public-url", "", "https origin")
	port := fs.Int("port", config.DefaultPort, "listen port")
	host := fs.String("listen-host", "", "listen address")
	workspace := fs.String("workspace", "~", "workspace")
	language := fs.String("language", "", "en or zh")
	if err := fs.Parse(args); err != nil {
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

func runStdio(args []string) int {
	fs := flag.NewFlagSet("stdio", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	workspace := fs.String("workspace", "", "")
	hold := fs.Int("hold-ms", 0, "")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	cfg, code := resolve(*workspace, *hold, 0)
	if code != 0 {
		return code
	}
	return serveStdio(cfg)
}

func runServe(args []string) int {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	workspace := fs.String("workspace", "", "")
	hold := fs.Int("hold-ms", 0, "")
	port := fs.Int("port", 0, "")
	host := fs.String("listen-host", "", "")
	stdio := fs.Bool("stdio", false, "")
	setupUI := fs.Bool("setup", false, "")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *stdio {
		cfg, code := resolve(*workspace, *hold, 0)
		if code != 0 {
			return code
		}
		return serveStdio(cfg)
	}
	if *setupUI {
		return runTUI(true, true)
	}
	cfg, err := config.Load()
	if errors.Is(err, config.ErrNotFound) {
		if !isTTY() {
			fmt.Fprintln(os.Stderr, i18n.T("err.no_config", map[string]any{"path": config.Path()}))
			return 1
		}
		return runTUI(false, true)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if *workspace != "" {
		expanded, err := config.ExpandWorkspace(*workspace)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		cfg.Workspace = expanded
	}
	if *hold != 0 {
		cfg.HoldMs = *hold
	}
	if *port != 0 {
		cfg.ListenPort = *port
	}
	if *host != "" {
		cfg.ListenHost = *host
	}
	return serveConfig(cfg)
}

func serveConfig(cfg config.Config) int {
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
	fmt.Println(i18n.T("cli.listening", map[string]any{"host": endpoint.ListenHost, "port": endpoint.ListenPort}))
	fmt.Println(strings.Join(setup.ClientLines(cfg), "\n"))
	printPassword()
	rt := runtime.New(cfg.HoldMs, cfg.Workspace)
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

func serveStdio(cfg config.Config) int {
	i18n.ApplyConfig(cfg.Language)
	rt := runtime.New(cfg.HoldMs, cfg.Workspace)
	fmt.Fprintln(os.Stderr, i18n.T("cli.stdio_started", nil))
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
