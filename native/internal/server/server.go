// Package server builds the stdio and local HTTP MCP entry points.
package server

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/luckfu/gemini-hands/native/internal/jsontext"
	"github.com/luckfu/gemini-hands/native/internal/runtime"
	"github.com/luckfu/gemini-hands/native/internal/tools"
	"github.com/luckfu/gemini-hands/native/internal/version"
)

// New builds an MCP server for this runtime. stdioInfo selects the stdio server_info shape.
func New(rt *runtime.Runtime, stdio bool, listenHost string, listenPort int) *mcp.Server {
	info := func() string { return httpInfo(rt, listenHost, listenPort) }
	if stdio {
		info = stdioInfo
	}
	server := mcp.NewServer(&mcp.Implementation{
		Name:    "gemini-hands",
		Title:   "Gemini Hands",
		Version: version.Version,
	}, &mcp.ServerOptions{Instructions: tools.Instructions(rt.Root())})
	tools.Mount(server, rt, info)
	return server
}

func stdioInfo() string {
	return `{"transport":"stdio","local":true}`
}

func httpInfo(rt *runtime.Runtime, host string, port int) string {
	local := fmt.Sprintf("http://127.0.0.1:%d/mcp", port)
	return "{" +
		`"connect":"local",` +
		`"localMcp":` + jsontext.Quote(local) + `,` +
		`"publicMcp":null,` +
		`"workspace":` + jsontext.Quote(rt.Workspace) +
		"}"
}

// Handler serves /mcp and /healthz. The MCP handler is local and has no OAuth.
func Handler(rt *runtime.Runtime, listenHost string, listenPort int) http.Handler {
	mcpServer := New(rt, false, listenHost, listenPort)
	stream := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server {
		return mcpServer
	}, &mcp.StreamableHTTPOptions{JSONResponse: true})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/healthz":
			writeHealth(w, rt, listenHost, listenPort)
		case r.URL.Path == "/mcp" || strings.HasPrefix(r.URL.Path, "/mcp/"):
			r2 := r.Clone(r.Context())
			r2.URL.Path = strings.TrimPrefix(r.URL.Path, "/mcp")
			if r2.URL.Path == "" {
				r2.URL.Path = "/"
			}
			r2.URL.RawPath = ""
			stream.ServeHTTP(w, r2)
		default:
			http.NotFound(w, r)
		}
	})
}

func writeHealth(w http.ResponseWriter, rt *runtime.Runtime, host string, port int) {
	local := fmt.Sprintf("http://127.0.0.1:%d/mcp", port)
	body := "{" +
		`"ok":true,` +
		`"connect":"local",` +
		`"tools":true,` +
		`"listen":` + jsontext.Quote(fmt.Sprintf("%s:%d", host, port)) + `,` +
		`"mcp":[` + jsontext.Quote(local) + `]`
	// A non-loopback listener has no OAuth. Don't hand the workspace path to
	// an unauthenticated health check, matching the Python /healthz rule.
	if loopback(host) {
		body += `,"workspace":` + jsontext.Quote(rt.Workspace)
	}
	body += `,"implementation":"go"}`
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write([]byte(body))
}

func loopback(host string) bool {
	switch strings.Trim(strings.TrimSpace(host), "[]") {
	case "127.0.0.1", "localhost", "::1":
		return true
	default:
		return false
	}
}

// ListenAndServe runs the local HTTP server until ctx is canceled, then stops commands.
func ListenAndServe(ctx context.Context, rt *runtime.Runtime, host string, port int) error {
	srv := &http.Server{
		Addr:              fmt.Sprintf("%s:%d", host, port),
		Handler:           Handler(rt, host, port),
		ReadHeaderTimeout: 10 * time.Second,
	}
	errCh := make(chan error, 1)
	go func() {
		errCh <- srv.ListenAndServe()
	}()
	select {
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdownCtx)
		rt.KillAll()
		return nil
	case err := <-errCh:
		rt.KillAll()
		if err == http.ErrServerClosed {
			return nil
		}
		return err
	}
}
