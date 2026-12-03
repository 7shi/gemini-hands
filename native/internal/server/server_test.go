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
	initRes := session.InitializeResult()
	if initRes.ServerInfo == nil || initRes.ServerInfo.Description == "" || len(initRes.ServerInfo.Icons) == 0 {
		t.Fatalf("serverInfo missing Description or Icons: %+v", initRes.ServerInfo)
	}
	if initRes.ServerInfo.Icons[0].MIMEType != "image/svg+xml" || !strings.HasPrefix(initRes.ServerInfo.Icons[0].Source, "data:image/svg+xml;base64,") {
		t.Fatalf("unexpected server icon: %+v", initRes.ServerInfo.Icons[0])
	}
	if initRes.Capabilities == nil || initRes.Capabilities.Logging != nil || initRes.Capabilities.Tools == nil || initRes.Capabilities.Tools.ListChanged {
		t.Fatalf("unexpected capabilities: %+v", initRes.Capabilities)
	}
	if !strings.Contains(initRes.Instructions, `{"text": str, "isError": bool}`) || !strings.Contains(initRes.Instructions, `res["text"]`) {
		t.Fatalf("instructions missing updated execute return hint: %s", initRes.Instructions)
	}
	switch rt.SandboxMode() {
	case "seatbelt":
		if !strings.Contains(initRes.Instructions, "Seatbelt") {
			t.Fatalf("instructions missing Seatbelt sandbox guidance: %s", initRes.Instructions)
		}
	case "bwrap":
		if !strings.Contains(initRes.Instructions, "bubblewrap") {
			t.Fatalf("instructions missing bubblewrap sandbox guidance: %s", initRes.Instructions)
		}
	}
	listed, err := session.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]bool{}
	byName := map[string]*mcp.Tool{}
	for _, tool := range listed.Tools {
		names[tool.Name] = true
		byName[tool.Name] = tool
		if tool.Annotations == nil {
			t.Fatalf("%s missing ToolAnnotations", tool.Name)
		}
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
	for _, name := range []string{"read_file", "list_dir", "grep_search", "find_by_name", "list_skills", "server_info", "poll_execution"} {
		if !byName[name].Annotations.ReadOnlyHint {
			t.Fatalf("%s should have ReadOnlyHint=true", name)
		}
	}
	for _, name := range []string{"write_file", "edit_file", "run_command", "manage_task", "execute", "cancel_execution"} {
		ann := byName[name].Annotations
		if ann.ReadOnlyHint || ann.DestructiveHint == nil || !*ann.DestructiveHint {
			t.Fatalf("%s should have ReadOnlyHint=false and DestructiveHint=true, got %+v", name, ann)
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
	mtRaw, err := json.Marshal(byName["manage_task"].InputSchema)
	if err != nil {
		t.Fatal(err)
	}
	var mtSchema struct {
		Properties map[string]struct {
			Enum []string `json:"enum"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(mtRaw, &mtSchema); err != nil {
		t.Fatal(err)
	}
	wantEnum := []string{"list", "status", "send_input", "kill"}
	gotEnum := mtSchema.Properties["Action"].Enum
	if len(gotEnum) != len(wantEnum) {
		t.Fatalf("manage_task Action enum=%v, want %v", gotEnum, wantEnum)
	}
	for i := range wantEnum {
		if gotEnum[i] != wantEnum[i] {
			t.Fatalf("manage_task Action enum[%d]=%q, want %q", i, gotEnum[i], wantEnum[i])
		}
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
	if payload["transport"] != "stdio" || payload["local"] != true || payload["sandbox"] != rt.SandboxMode() {
		t.Fatalf("server_info %s (want sandbox=%q)", textOf(info), rt.SandboxMode())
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
	activity := rt.Activity()
	if len(activity) < 4 {
		t.Fatalf("expected recorded activity for direct calls, got %#v", activity)
	}
	sawWriteOK, sawReadOK, sawReadErr := false, false, false
	for _, row := range activity {
		switch row.Tool {
		case "write_file":
			if !row.IsError {
				sawWriteOK = true
			}
		case "read_file":
			if row.IsError && strings.Contains(row.Output, "outside") {
				sawReadErr = true
			} else if !row.IsError && strings.Contains(row.Output, "alpha") {
				sawReadOK = true
			}
		}
	}
	if !sawWriteOK || !sawReadOK || !sawReadErr {
		t.Fatalf("missing expected activity rows: write=%v readOK=%v readErr=%v rows=%#v", sawWriteOK, sawReadOK, sawReadErr, activity)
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
	code := "print('step1')\nawait tools.write_file({'Path': '" + path + "', 'Content': 'from code'})\nfound = await tools.read_file({'Path': '" + path + "'})\nreturn found['text']\n"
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
	logs, _ := payload["logs"].([]any)
	if len(logs) != 1 || logs[0] != "step1" {
		t.Fatalf("expected print log step1, got %#v", payload["logs"])
	}

	if rt.SandboxActive() {
		cmdCode := "res = await tools.run_command({'CommandLine': 'git init -q && git config user.email a@b.example && git config user.name T && echo x > f.txt && git add f.txt && git commit -qm init && echo y > f.txt && git reset --hard', 'toolSummary': 'git reset in sandbox', 'WaitMsBeforeAsync': 10000})\nreturn res\n"
		cmdRes, err := session.CallTool(ctx, &mcp.CallToolParams{
			Name:      "execute",
			Arguments: map[string]any{"code": cmdCode, "yield_time_ms": 3000},
		})
		if err != nil || cmdRes.IsError {
			t.Fatalf("execute run_command in sandbox: %+v %v", cmdRes, err)
		}
		var cmdSnap map[string]any
		if err := json.Unmarshal([]byte(textOf(cmdRes)), &cmdSnap); err != nil {
			t.Fatal(textOf(cmdRes), err)
		}
		for i := 0; i < 4 && cmdSnap["running"] == true; i++ {
			pollCmd, err := session.CallTool(ctx, &mcp.CallToolParams{
				Name:      "poll_execution",
				Arguments: map[string]any{"execution_id": cmdSnap["execution_id"], "yield_time_ms": 3000},
			})
			if err != nil || pollCmd.IsError {
				t.Fatalf("poll execute run_command: %+v %v", pollCmd, err)
			}
			cmdSnap = nil
			if err := json.Unmarshal([]byte(textOf(pollCmd)), &cmdSnap); err != nil {
				t.Fatal(textOf(pollCmd), err)
			}
		}
		outMap, _ := cmdSnap["result"].(map[string]any)
		if cmdSnap["status"] != "completed" || outMap == nil || outMap["isError"] != false || !strings.Contains(fmt.Sprint(outMap["text"]), "code 0") {
			t.Fatalf("unexpected execute run_command result: %#v", cmdSnap)
		}
	}

	// Verify rt.KillAll() stops a running execute worker via OnClose.
	longRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "execute",
		Arguments: map[string]any{"code": "await sleep(30)\nreturn 'done'\n", "yield_time_ms": 200},
	})
	if err != nil || longRes.IsError {
		t.Fatalf("long execute: %+v %v", longRes, err)
	}
	var longSnap map[string]any
	if err := json.Unmarshal([]byte(textOf(longRes)), &longSnap); err != nil {
		t.Fatal(err)
	}
	if longSnap["running"] != true {
		t.Fatalf("expected running long execute, got %#v", longSnap)
	}
	rt.KillAll()
	pollRes, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name:      "poll_execution",
		Arguments: map[string]any{"execution_id": longSnap["execution_id"], "yield_time_ms": 500},
	})
	if err != nil || pollRes.IsError {
		t.Fatalf("poll after KillAll: %+v %v", pollRes, err)
	}
	var pollSnap map[string]any
	if err := json.Unmarshal([]byte(textOf(pollRes)), &pollSnap); err != nil {
		t.Fatal(err)
	}
	if pollSnap["status"] != "cancelled" || pollSnap["running"] != false {
		t.Fatalf("expected cancelled after KillAll, got %#v", pollSnap)
	}
}

func TestBackgroundNoticeUsesSeparateContentBlock(t *testing.T) {
	root := t.TempDir()
	rt := runtime.New(250, root)
	t.Cleanup(func() { rt.KillAll() })
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	clientTransport, serverTransport := mcp.NewInMemoryTransports()
	mcpServer := New(rt, true, "", 0)
	go func() { _ = mcpServer.Run(ctx, serverTransport) }()
	client := mcp.NewClient(&mcp.Implementation{Name: "notice-test", Version: "0"}, nil)
	session, err := client.Connect(ctx, clientTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()

	started, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "run_command",
		Arguments: map[string]any{
			"CommandLine":       "sleep 30",
			"toolSummary":       "bg sleep for notice test",
			"WaitMsBeforeAsync": 500,
		},
	})
	if err != nil || started.IsError {
		t.Fatalf("run_command: %+v %v", started, err)
	}
	startedText := textOf(started)
	if !strings.Contains(startedText, "task id:") {
		t.Fatalf("expected background task id, got %s", startedText)
	}
	taskID := strings.TrimSpace(strings.Split(strings.Split(startedText, "task id: ")[1], "\n")[0])
	sid := strings.Split(taskID, "/")[0]
	if !runtime.KillByID(rt, taskID) {
		t.Fatalf("KillByID(%q) returned false", taskID)
	}
	// Block directly via runtime until task.wait queues the notice and closes task.done,
	// without going through an MCP tool wrapper (which would consume TakeNotices).
	if _, err := runtime.ManageTask(rt, rt.Session(sid), "status", taskID, nil); err != nil {
		t.Fatalf("runtime.ManageTask status: %v", err)
	}

	info, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "server_info"})
	if err != nil || info.IsError {
		t.Fatalf("server_info: %+v %v", info, err)
	}
	if len(info.Content) != 2 {
		t.Fatalf("expected 2 content blocks (json + notice), got %d: %#v", len(info.Content), info.Content)
	}
	primary, ok0 := info.Content[0].(*mcp.TextContent)
	notice, ok1 := info.Content[1].(*mcp.TextContent)
	if !ok0 || !ok1 {
		t.Fatalf("expected both content blocks to be TextContent: %#v", info.Content)
	}
	var payload map[string]any
	if err := json.Unmarshal([]byte(primary.Text), &payload); err != nil {
		t.Fatalf("primary block must stay valid JSON, got %q: %v", primary.Text, err)
	}
	if payload["transport"] != "stdio" || payload["local"] != true {
		t.Fatalf("unexpected server_info JSON: %#v", payload)
	}
	if !strings.Contains(notice.Text, "Task "+taskID+" was canceled.") {
		t.Fatalf("unexpected notice block: %q", notice.Text)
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
