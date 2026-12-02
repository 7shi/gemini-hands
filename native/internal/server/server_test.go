package server

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/luckfu/gemini-hands/native/internal/codemode"
	"github.com/luckfu/gemini-hands/native/internal/runtime"
	"github.com/luckfu/gemini-hands/native/internal/tools"
)

func TestMain(m *testing.M) {
	if codemode.IsWorker(os.Args[1:]) {
		codemode.RunWorker()
		return
	}
	os.Exit(m.Run())
}

func TestHealthzAndInstructions(t *testing.T) {
	root := t.TempDir()
	rt := runtime.New(1000, root)
	handler := Handler(rt, "127.0.0.1", 7676)
	req := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d", rec.Code)
	}
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body["ok"] != true || body["connect"] != "local" || body["implementation"] != "go" {
		t.Fatalf("health: %s", rec.Body.Bytes())
	}
	if body["workspace"] != root {
		t.Fatalf("workspace %v", body["workspace"])
	}
	public := httptest.NewRecorder()
	HandlerWith(rt, Options{Connect: "public", PublicBase: "https://space.example.com", ListenHost: "0.0.0.0", ListenPort: 7676}).ServeHTTP(public, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	var open map[string]any
	if err := json.Unmarshal(public.Body.Bytes(), &open); err != nil {
		t.Fatal(err)
	}
	if _, ok := open["workspace"]; ok {
		t.Fatalf("non-loopback healthz leaked the workspace: %s", public.Body.Bytes())
	}
	instructions := tools.Instructions(rt.Root())
	if !strings.Contains(instructions, "Workspace root: "+rt.Root()) {
		t.Fatal(instructions)
	}
	if !strings.HasSuffix(instructions, "Workspace root: "+rt.Root()+"\n") {
		t.Fatal("workspace root should close the instructions when no index files exist")
	}
	if strings.Contains(instructions, "Skills:") || strings.Contains(instructions, "project convention") {
		t.Fatal("empty workspace should not invent an index")
	}
}

func TestInitializeIndexAndListSkills(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, ".agents", "skills", "demo"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "AGENTS.md"), []byte("# agents\nBODY\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	skill := "---\nname: demo\ndescription: Demo skill\n---\nBODY\n"
	if err := os.WriteFile(filepath.Join(root, ".agents", "skills", "demo", "SKILL.md"), []byte(skill), 0o644); err != nil {
		t.Fatal(err)
	}
	rt := runtime.New(1000, root)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	clientTransport, serverTransport := mcp.NewInMemoryTransports()
	mcpServer := New(rt, true, "", 0)
	go func() { _ = mcpServer.Run(ctx, serverTransport) }()
	client := mcp.NewClient(&mcp.Implementation{Name: "skills", Version: "0"}, nil)
	session, err := client.Connect(ctx, clientTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	instructions := ""
	if session.InitializeResult() != nil {
		instructions = session.InitializeResult().Instructions
	}
	if !strings.Contains(instructions, "Workspace root: "+rt.Root()) || !strings.Contains(instructions, "AGENTS.md:") || !strings.Contains(instructions, "demo — Demo skill —") {
		t.Fatalf("instructions: %s", instructions)
	}
	if strings.Contains(instructions, "BODY") {
		t.Fatalf("body leaked: %s", instructions)
	}
	listed, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "list_skills"})
	if err != nil || listed.IsError {
		t.Fatalf("list_skills: %+v %v", listed, err)
	}
	var payload map[string]any
	if err := json.Unmarshal([]byte(textOf(listed)), &payload); err != nil {
		t.Fatal(textOf(listed), err)
	}
	skills, _ := payload["skills"].([]any)
	if len(skills) != 1 {
		t.Fatalf("skills %#v", payload)
	}
}

func TestMCPReadAndWrite(t *testing.T) {
	root := t.TempDir()
	rt := runtime.New(2000, root)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	clientTransport, serverTransport := mcp.NewInMemoryTransports()
	mcpServer := New(rt, true, "", 0)
	go func() {
		_ = mcpServer.Run(ctx, serverTransport)
	}()
	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "0"}, nil)
	session, err := client.Connect(ctx, clientTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	if session.InitializeResult() == nil || !strings.Contains(session.InitializeResult().Instructions, "Workspace root: "+rt.Root()) {
		t.Fatal("initialize instructions missing the workspace")
	}
	listed, err := session.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]bool{}
	for _, tool := range listed.Tools {
		names[tool.Name] = true
		encoded, err := json.Marshal(tool.InputSchema)
		if err != nil {
			t.Fatal(err)
		}
		blob := string(encoded)
		for _, banned := range []string{"additionalProperties", "$defs", "$schema"} {
			if strings.Contains(blob, banned) {
				t.Fatalf("%s schema contains %s: %s", tool.Name, banned, blob)
			}
		}
	}
	for _, name := range []string{"read_file", "write_file", "edit_file", "list_dir", "grep_search", "find_by_name", "run_command", "manage_task", "list_skills", "server_info"} {
		if !names[name] {
			t.Fatalf("missing tool %s", name)
		}
	}
	if !names["execute"] || !names["poll_execution"] || !names["cancel_execution"] {
		t.Fatal("code mode tools should be registered")
	}
	path := filepath.Join(root, "note.txt")
	wrote, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "write_file",
		Arguments: map[string]any{
			"Path":    path,
			"Content": "alpha\n",
		},
	})
	if err != nil || wrote.IsError {
		t.Fatalf("write: %+v err %v", wrote, err)
	}
	read, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "read_file",
		Arguments: map[string]any{"Path": path},
	})
	if err != nil || read.IsError {
		t.Fatalf("read: %+v err %v", read, err)
	}
	if !strings.Contains(textOf(read), "alpha") {
		t.Fatalf("read text: %s", textOf(read))
	}
	info, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "server_info"})
	if err != nil || info.IsError {
		t.Fatalf("info: %+v err %v", info, err)
	}
	var payload map[string]any
	if err := json.Unmarshal([]byte(textOf(info)), &payload); err != nil {
		t.Fatal(err)
	}
	if payload["transport"] != "stdio" || payload["local"] != true {
		t.Fatalf("server_info %s", textOf(info))
	}
	outside := filepath.Join(t.TempDir(), "nope.txt")
	denied, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "read_file",
		Arguments: map[string]any{"Path": outside},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !denied.IsError || !strings.Contains(textOf(denied), "outside") {
		t.Fatalf("outside read: %+v %s", denied, textOf(denied))
	}
}

func TestHTTPStreamableSession(t *testing.T) {
	root := t.TempDir()
	rt := runtime.New(2000, root)
	ts := httptest.NewServer(Handler(rt, "127.0.0.1", 7676))
	defer ts.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	client := mcp.NewClient(&mcp.Implementation{Name: "http-test", Version: "0"}, nil)
	session, err := client.Connect(ctx, &mcp.StreamableClientTransport{
		Endpoint:             ts.URL + "/mcp",
		DisableStandaloneSSE: true,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	path := filepath.Join(root, "from-http.txt")
	wrote, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "write_file",
		Arguments: map[string]any{
			"Path":    path,
			"Content": "via http\n",
		},
	})
	if err != nil || wrote.IsError {
		t.Fatalf("write: %+v %v", wrote, err)
	}
	body, err := os.ReadFile(path)
	if err != nil || string(body) != "via http\n" {
		t.Fatalf("file %q err %v", body, err)
	}
	info, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "server_info"})
	if err != nil || info.IsError {
		t.Fatalf("info: %+v %v", info, err)
	}
	if !strings.Contains(textOf(info), `"connect":"local"`) || !strings.Contains(textOf(info), root) {
		t.Fatalf("server_info %s", textOf(info))
	}
}

func TestHTTPMCEndpointResponds(t *testing.T) {
	root := t.TempDir()
	rt := runtime.New(1000, root)
	ts := httptest.NewServer(Handler(rt, "127.0.0.1", 7676))
	defer ts.Close()
	resp, err := http.Get(ts.URL + "/healthz")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != 200 || !strings.Contains(string(body), `"ok":true`) {
		t.Fatalf("health %d %s", resp.StatusCode, body)
	}
	missing, err := http.Get(ts.URL + "/nope")
	if err != nil {
		t.Fatal(err)
	}
	missing.Body.Close()
	if missing.StatusCode != http.StatusNotFound {
		t.Fatalf("status %d", missing.StatusCode)
	}
	_ = os.Stderr
}

func TestExecuteRoundTrip(t *testing.T) {
	root := t.TempDir()
	rt := runtime.New(3000, root)
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	clientTransport, serverTransport := mcp.NewInMemoryTransports()
	mcpServer := New(rt, true, "", 0)
	go func() { _ = mcpServer.Run(ctx, serverTransport) }()
	client := mcp.NewClient(&mcp.Implementation{Name: "exec", Version: "0"}, nil)
	session, err := client.Connect(ctx, clientTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	path := filepath.Join(root, "from-code.txt")
	code := "await tools.write_file({'Path': '" + path + "', 'Content': 'from code'})\nfound = await tools.read_file({'Path': '" + path + "'})\nreturn found['text']\n"
	res, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "execute",
		Arguments: map[string]any{"code": code, "yield_time_ms": 3000},
	})
	if err != nil || res.IsError {
		t.Fatalf("execute: %+v %v", res, err)
	}
	var payload map[string]any
	if err := json.Unmarshal([]byte(textOf(res)), &payload); err != nil {
		t.Fatal(textOf(res), err)
	}
	if payload["status"] != "completed" || !strings.Contains(fmt.Sprint(payload["result"]), "from code") {
		t.Fatalf("payload %#v text %s", payload, textOf(res))
	}
}

func textOf(result *mcp.CallToolResult) string {
	var b strings.Builder
	for _, item := range result.Content {
		if text, ok := item.(*mcp.TextContent); ok {
			b.WriteString(text.Text)
		}
	}
	return b.String()
}
