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

	"github.com/luckfu/gemini-hands/native/internal/config"
	"github.com/luckfu/gemini-hands/native/internal/runtime"
	"github.com/luckfu/gemini-hands/native/internal/server"
	"github.com/luckfu/gemini-hands/native/internal/version"
)

func main() {
	if len(os.Args) < 2 {
		usage(os.Stderr)
		os.Exit(2)
	}
	switch os.Args[1] {
	case "stdio":
		os.Exit(runStdio(os.Args[2:]))
	case "serve":
		os.Exit(runServe(os.Args[2:]))
	case "version", "--version", "-version":
		fmt.Printf("gemini-hands native %s\n", version.Version)
	case "help", "--help", "-h":
		usage(os.Stdout)
	case "init", "setup", "doctor", "status", "password", "url", "stop", "config":
		fmt.Fprintf(os.Stderr, "gemini-hands %s is not in the native build. Use the Python release for setup, OAuth, tunnels, and the terminal UI.\n", os.Args[1])
		os.Exit(2)
	default:
		usage(os.Stderr)
		os.Exit(2)
	}
}

func usage(out *os.File) {
	fmt.Fprintf(out, `gemini-hands native %s

Native single-file build. It speaks MCP over stdio and local HTTP.
File, search, and command tools use the same workspace boundary and
sensitive-path checks as the Python app. OAuth, tunnels, Code Mode, and
the terminal UI stay in the Python build.

Usage:
  gemini-hands stdio [--workspace PATH] [--hold-ms N]
  gemini-hands serve [--workspace PATH] [--port N] [--listen-host HOST] [--hold-ms N]
  gemini-hands version

serve listens on 127.0.0.1:7676 unless you pass --listen-host. This build
has no OAuth, so do not publish a non-loopback address.
`, version.Version)
}

func runStdio(args []string) int {
	fs := flag.NewFlagSet("stdio", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	workspace := fs.String("workspace", "", "absolute workspace, or ~ for the home directory")
	hold := fs.Int("hold-ms", 0, "how long a command may block, from 500 to 55000")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	cfg, code := resolve(*workspace, *hold, 0, "")
	if code != 0 {
		return code
	}
	return serveStdio(cfg)
}

func runServe(args []string) int {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	fs.SetOutput(os.Stderr)
	workspace := fs.String("workspace", "", "absolute workspace, or ~ for the home directory")
	hold := fs.Int("hold-ms", 0, "how long a command may block, from 500 to 55000")
	port := fs.Int("port", 0, "local TCP port")
	hostFlag := fs.String("listen-host", "", "address to bind; defaults to 127.0.0.1")
	stdio := fs.Bool("stdio", false, "speak MCP on stdin and stdout instead of HTTP")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *stdio {
		cfg, code := resolve(*workspace, *hold, 0, "")
		if code != 0 {
			return code
		}
		return serveStdio(cfg)
	}
	cfg, code := resolve(*workspace, *hold, *port, *hostFlag)
	if code != 0 {
		return code
	}
	host, warned := chooseHost(*hostFlag, cfg.ListenHost)
	if warned {
		fmt.Fprintf(os.Stderr, "Ignoring listenHost %s from config. This build has no OAuth and stays on 127.0.0.1 unless you pass --listen-host.\n", cfg.ListenHost)
	}
	if !isLoopback(host) {
		fmt.Fprintf(os.Stderr, "Warning: %s has no authentication. Anyone who can reach this port can use the tools.\n", host)
	}
	rt := runtime.New(cfg.HoldMs, cfg.Workspace)
	fmt.Printf("Listening on %s:%d\n", host, cfg.ListenPort)
	fmt.Printf("MCP: http://127.0.0.1:%d/mcp\n", cfg.ListenPort)
	fmt.Printf("Workspace: %s\n", rt.Root())
	fmt.Fprintln(os.Stderr, "OAuth, tunnels, and the terminal UI are in the Python build.")
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	if err := server.ListenAndServe(ctx, rt, host, cfg.ListenPort); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return 0
}

func serveStdio(cfg config.Config) int {
	rt := runtime.New(cfg.HoldMs, cfg.Workspace)
	fmt.Fprintf(os.Stderr, "gemini-hands native stdio\nworkspace: %s\n", rt.Root())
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

func resolve(workspace string, hold, port int, host string) (config.Config, int) {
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
		if hold < 500 || hold > 55_000 {
			fmt.Fprintln(os.Stderr, "hold-ms must be from 500 to 55000")
			return config.Config{}, 1
		}
		cfg.HoldMs = hold
	}
	if port != 0 {
		if port < 1 || port > 65535 {
			fmt.Fprintln(os.Stderr, "port must be from 1 to 65535")
			return config.Config{}, 1
		}
		cfg.ListenPort = port
	}
	if cfg.ListenPort == 0 {
		cfg.ListenPort = config.DefaultPort
	}
	if host != "" {
		cfg.ListenHost = host
	}
	return cfg, 0
}

func chooseHost(flagHost, configured string) (string, bool) {
	if flagHost != "" {
		return flagHost, false
	}
	if configured != "" && isLoopback(configured) {
		return configured, false
	}
	if configured != "" && !isLoopback(configured) {
		return "127.0.0.1", true
	}
	return "127.0.0.1", false
}

func isLoopback(host string) bool {
	switch strings.Trim(strings.TrimSpace(host), "[]") {
	case "127.0.0.1", "localhost", "::1":
		return true
	default:
		return false
	}
}
