// Package tools registers the workspace tools on an MCP server.
package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/luckfu/gemini-hands/native/internal/files"
	"github.com/luckfu/gemini-hands/native/internal/runtime"
	"github.com/luckfu/gemini-hands/native/internal/search"
	"github.com/luckfu/gemini-hands/native/internal/skills"
	"github.com/luckfu/gemini-hands/native/internal/toolerr"
)

const maxToolOutputBytes = 64 * 1024

const baseGuide = `These tools run on the owner's computer. Pass absolute paths inside the configured workspace directory; file and search tools are confined to that workspace and deny sensitive credential paths. run_command starts in the configured workspace.

Prefer list_dir, grep_search, and find_by_name for looking around. Use run_command for tests, builds, and git.

read_file returns 1-based line numbers for text files and inline image content for PNG/JPEG/GIF/WebP images up to 5 MB. edit_file requires Target to match exactly once unless ReplaceAll is true.

Non-daemon commands wait on the server before returning. If a command comes back with a task id, call manage_task with Action "status" and that TaskId; the server waits again until it finishes or the hold expires.

When a change touches many files, call execute with an async Python-subset body. Each await tools.* call returns {"text": str, "isError": bool}. Example: res = await tools.read_file({"Path": "/abs/path"}); return res["text"]. The same shape works for write_file, edit_file, run_command, manage_task, list_dir, grep_search, and find_by_name. Note: this Go worker is not CPython; imports, class, with, match, yield, walrus (:=), and decorators are rejected, and re uses Go RE2 (no backreferences or look-around).

A path written by one Gemini session is claimed. Another session cannot write that path or its children.

`

func guideText(sandboxMode string) string {
	switch sandboxMode {
	case "seatbelt":
		return baseGuide + "Commands run inside a macOS Seatbelt sandbox with an isolated writable HOME (harmless configs projected): files inside the workspace are authorized for read/write, writes outside workspace/HOME/temp and access to sensitive credentials (including SSH private keys) or personal home folders are blocked by the OS (pass --sandbox-ro for extra read-only host paths).\n"
	case "bwrap":
		return baseGuide + "Commands run inside a Linux bubblewrap (bwrap) sandbox with isolated writable HOME and virtual /tmp: files inside the workspace are authorized for read/write, while writes outside and access to sensitive credentials (including SSH private keys) or personal home folders are blocked by the OS (pass --sandbox-ro for extra read-only host paths).\n"
	default:
		return baseGuide + "Destructive commands are refused until the owner approves (on the audit page in remote mode, or in chat locally) and the same call is retried with Confirm true.\n"
	}
}

// Instructions is the initialize text: the tool guide, the workspace root, then
// any AGENTS.md / CLAUDE.md lines and the .agents/skills index.
func Instructions(root string) string {
	return skills.Render(guideText("none"), root, skills.Load(root))
}

// InstructionsFor renders the initialize text using rt's workspace and sandbox policy.
func InstructionsFor(rt *runtime.Runtime) string {
	if rt == nil {
		return ""
	}
	return skills.Render(guideText(rt.SandboxMode()), rt.Root(), skills.Load(rt.Root()))
}

// Result is the text (and optional image) a tool returns.
type Result struct {
	Text      string
	ImageMIME string
	Image     []byte
}

type ReadFileIn struct {
	Path       string `json:"Path"`
	StartLine  *int   `json:"StartLine,omitempty"`
	EndLine    *int   `json:"EndLine,omitempty"`
	ByteOffset *int   `json:"ByteOffset,omitempty"`
}

type WriteFileIn struct {
	Path      string `json:"Path"`
	Content   string `json:"Content"`
	Overwrite bool   `json:"Overwrite,omitempty"`
	Append    bool   `json:"Append,omitempty"`
}

type EditFileIn struct {
	Path        string `json:"Path"`
	Target      string `json:"Target"`
	Replacement string `json:"Replacement"`
	ReplaceAll  bool   `json:"ReplaceAll,omitempty"`
}

type PathIn struct {
	Path string `json:"Path"`
}

type GrepIn struct {
	Path            string `json:"Path"`
	Query           string `json:"Query"`
	CaseInsensitive bool   `json:"CaseInsensitive,omitempty"`
	IsRegex         bool   `json:"IsRegex,omitempty"`
}

type FindIn struct {
	Path    string `json:"Path"`
	Pattern string `json:"Pattern"`
}

type RunIn struct {
	CommandLine       string `json:"CommandLine"`
	ToolSummary       string `json:"toolSummary"`
	WaitMsBeforeAsync int    `json:"WaitMsBeforeAsync"`
	IsDaemon          bool   `json:"IsDaemon,omitempty"`
	Confirm           bool   `json:"Confirm,omitempty"`
}

type ManageIn struct {
	Action string  `json:"Action"`
	TaskID *string `json:"TaskId,omitempty"`
	Input  *string `json:"Input,omitempty"`
}

type empty struct{}

// Mount registers the core tools. serverInfo is the server_info body for this transport.
func Mount(server *mcp.Server, rt *runtime.Runtime, serverInfo func() string) {
	mcp.AddTool(server, &mcp.Tool{
		Name:        "read_file",
		Description: "Read a text file (with line numbers, up to 800 lines or 46080 bytes) or an image file (PNG/JPEG/GIF/WebP up to 5 MB) inside the workspace.",
		Annotations: readOnlyHints("Read File"),
		InputSchema: schema([]string{"Path"},
			prop{"Path", "string", "Absolute path of the file inside the workspace."},
			prop{"StartLine", "integer", "First line to read, starting at 1."},
			prop{"EndLine", "integer", "Last line to read, inclusive."},
			prop{"ByteOffset", "integer", "Byte offset into the selected text."},
		),
	}, func(ctx context.Context, req *mcp.CallToolRequest, in ReadFileIn) (*mcp.CallToolResult, any, error) {
		sid := sessionID(req)
		result, err := ReadFile(rt, sid, in)
		if err != nil {
			recordCall(rt, sid, "read_file", in, "", err)
			return nil, nil, err
		}
		return callResultRecorded(rt, sid, "", "read_file", in, result), nil, nil
	})
	mcp.AddTool(server, &mcp.Tool{
		Name:        "write_file",
		Description: "Create or replace a regular file inside the workspace. Parent directories are created. Set Overwrite or Append when the file exists.",
		Annotations: writeHints("Write File", false, false),
		InputSchema: schema([]string{"Path", "Content"},
			prop{"Path", "string", "Absolute path of the file inside the workspace."},
			prop{"Content", "string", "Full contents to write."},
			prop{"Overwrite", "boolean", "Replace an existing file."},
			prop{"Append", "boolean", "Append to an existing file (prepends a newline if the file does not end with one)."},
		),
	}, func(ctx context.Context, req *mcp.CallToolRequest, in WriteFileIn) (*mcp.CallToolResult, any, error) {
		sid := sessionID(req)
		text, err := WriteFile(rt, sid, in)
		if err != nil {
			recordCall(rt, sid, "write_file", in, "", err)
			return nil, nil, err
		}
		return textResultRecorded(rt, sid, "", "write_file", in, text), nil, nil
	})
	mcp.AddTool(server, &mcp.Tool{
		Name:        "edit_file",
		Description: "Replace exact Target text in a file inside the workspace. Target must match exactly once unless ReplaceAll is true.",
		Annotations: writeHints("Edit File", false, false),
		InputSchema: schema([]string{"Path", "Target", "Replacement"},
			prop{"Path", "string", "Absolute path of the file inside the workspace."},
			prop{"Target", "string", "Exact text to replace."},
			prop{"Replacement", "string", "Text to put in place of Target. Empty deletes it."},
			prop{"ReplaceAll", "boolean", "Replace every occurrence instead of requiring a unique match."},
		),
	}, func(ctx context.Context, req *mcp.CallToolRequest, in EditFileIn) (*mcp.CallToolResult, any, error) {
		sid := sessionID(req)
		text, err := EditFile(rt, sid, in)
		if err != nil {
			recordCall(rt, sid, "edit_file", in, "", err)
			return nil, nil, err
		}
		return textResultRecorded(rt, sid, "", "edit_file", in, text), nil, nil
	})
	mcp.AddTool(server, &mcp.Tool{
		Name:        "list_dir",
		Description: "List one directory inside the workspace. Prefer this over a shell ls.",
		Annotations: readOnlyHints("List Directory"),
		InputSchema: schema([]string{"Path"}, prop{"Path", "string", "Absolute directory path inside the workspace."}),
	}, func(ctx context.Context, req *mcp.CallToolRequest, in PathIn) (*mcp.CallToolResult, any, error) {
		sid := sessionID(req)
		text, err := ListDir(rt, in.Path)
		if err != nil {
			recordCall(rt, sid, "list_dir", in, "", err)
			return nil, nil, err
		}
		return textResultRecorded(rt, sid, "", "list_dir", in, text), nil, nil
	})
	mcp.AddTool(server, &mcp.Tool{
		Name:        "grep_search",
		Description: "Search file contents under a workspace path. Prefer this over a shell grep.",
		Annotations: readOnlyHints("Search File Contents"),
		InputSchema: schema([]string{"Path", "Query"},
			prop{"Path", "string", "Absolute file or directory inside the workspace."},
			prop{"Query", "string", "Text to find. A regular expression when IsRegex is true."},
			prop{"CaseInsensitive", "boolean", "Ignore case."},
			prop{"IsRegex", "boolean", "Treat Query as a regular expression."},
		),
	}, func(ctx context.Context, req *mcp.CallToolRequest, in GrepIn) (*mcp.CallToolResult, any, error) {
		sid := sessionID(req)
		text, err := Grep(rt, in)
		if err != nil {
			recordCall(rt, sid, "grep_search", in, "", err)
			return nil, nil, err
		}
		return textResultRecorded(rt, sid, "", "grep_search", in, text), nil, nil
	})
	mcp.AddTool(server, &mcp.Tool{
		Name:        "find_by_name",
		Description: "Find files or directories by name glob inside the workspace. Prefer this over find or ls.",
		Annotations: readOnlyHints("Find Files by Name"),
		InputSchema: schema([]string{"Path", "Pattern"},
			prop{"Path", "string", "Absolute directory to search inside the workspace."},
			prop{"Pattern", "string", "Glob matched against each name, such as *.py."},
		),
	}, func(ctx context.Context, req *mcp.CallToolRequest, in FindIn) (*mcp.CallToolResult, any, error) {
		sid := sessionID(req)
		text, err := Find(rt, in)
		if err != nil {
			recordCall(rt, sid, "find_by_name", in, "", err)
			return nil, nil, err
		}
		return textResultRecorded(rt, sid, "", "find_by_name", in, text), nil, nil
	})
	mcp.AddTool(server, &mcp.Tool{
		Name:        "run_command",
		Description: "Run a shell command in the workspace. The server waits for it to finish. A long command returns a task id for manage_task.",
		Annotations: writeHints("Run Shell Command", false, true),
		InputSchema: schema([]string{"CommandLine", "toolSummary", "WaitMsBeforeAsync"},
			prop{"CommandLine", "string", "Exact command line."},
			prop{"toolSummary", "string", "Short noun phrase describing the command."},
			prop{"WaitMsBeforeAsync", "integer", "Hint from 500 to 10000. The server may wait longer."},
			prop{"IsDaemon", "boolean", "True for a process that should stay running, such as a dev server."},
			prop{"Confirm", "boolean", "Optional confirmation flag used only when OS sandboxing is inactive and a command was refused."},
		),
	}, func(ctx context.Context, req *mcp.CallToolRequest, in RunIn) (*mcp.CallToolResult, any, error) {
		sid := sessionID(req)
		text, err := Run(rt, sid, in)
		if err != nil {
			recordCall(rt, sid, "run_command", in, "", err)
			return nil, nil, err
		}
		return textResultRecorded(rt, sid, "", "run_command", in, text), nil, nil
	})
	mcp.AddTool(server, &mcp.Tool{
		Name:        "manage_task",
		Description: "List, wait on, write to, or kill a background command from this session.",
		Annotations: writeHints("Manage Background Task", false, false),
		InputSchema: schema([]string{"Action"},
			enumProp{"Action", "string", "Operation to perform on background tasks.", []string{"list", "status", "send_input", "kill"}},
			prop{"TaskId", "string", "Task id returned by run_command."},
			prop{"Input", "string", "Bytes to write to the task. Required for send_input."},
		),
	}, func(ctx context.Context, req *mcp.CallToolRequest, in ManageIn) (*mcp.CallToolResult, any, error) {
		sid := sessionID(req)
		text, err := Manage(rt, sid, in)
		if err != nil {
			recordCall(rt, sid, "manage_task", in, "", err)
			return nil, nil, err
		}
		skip := ""
		if in.TaskID != nil {
			skip = *in.TaskID
		}
		return textResultRecorded(rt, sid, skip, "manage_task", in, text), nil, nil
	})
	mcp.AddTool(server, &mcp.Tool{
		Name:        "list_skills",
		Description: "Return the workspace skill and convention index as JSON (name, description, and absolute path). Does not include file bodies.",
		Annotations: readOnlyHints("List Workspace Skills"),
		InputSchema: schema(nil),
	}, func(ctx context.Context, req *mcp.CallToolRequest, _ empty) (*mcp.CallToolResult, any, error) {
		sid := sessionID(req)
		text, err := skills.Load(rt.Root()).JSON()
		if err != nil {
			recordCall(rt, sid, "list_skills", empty{}, "", err)
			return nil, nil, err
		}
		return textResultRecorded(rt, sid, "", "list_skills", empty{}, text), nil, nil
	})
	mcp.AddTool(server, &mcp.Tool{
		Name:        "server_info",
		Description: "Report how this process is reachable. Does not read files or run commands.",
		Annotations: readOnlyHints("Server Info"),
		InputSchema: schema(nil),
	}, func(ctx context.Context, req *mcp.CallToolRequest, _ empty) (*mcp.CallToolResult, any, error) {
		return textResultRecorded(rt, sessionID(req), "", "server_info", empty{}, serverInfo()), nil, nil
	})
}

// ReadFile reads a workspace file, or an image when no line or byte window is set.
func ReadFile(rt *runtime.Runtime, sessionID string, in ReadFileIn) (Result, error) {
	path, err := allowed(rt, in.Path)
	if err != nil {
		return Result{}, err
	}
	if in.StartLine == nil && in.EndLine == nil && in.ByteOffset == nil {
		mime, data, ok, imgErr := files.ReadImage(path)
		if imgErr != nil {
			return Result{}, wrapOS("read_file", imgErr)
		}
		if ok {
			return Result{
				Text:      "Image " + path + " (" + mime + ", " + itoa(len(data)) + " bytes)",
				ImageMIME: mime,
				Image:     data,
			}, nil
		}
	}
	text, err := files.ReadFile(path, in.StartLine, in.EndLine, in.ByteOffset)
	if err != nil {
		return Result{}, wrapOS("read_file", err)
	}
	_ = sessionID
	return Result{Text: text}, nil
}

// WriteFile writes a workspace file and claims the path for the session.
func WriteFile(rt *runtime.Runtime, sessionID string, in WriteFileIn) (string, error) {
	path, err := allowed(rt, in.Path)
	if err != nil {
		return "", err
	}
	session := rt.Session(sessionID)
	var text string
	err = rt.WithPath(path, func() error {
		if err := rt.EnsureClaim(session, path); err != nil {
			return err
		}
		written, err := files.WriteFile(path, in.Content, in.Overwrite, in.Append)
		if err != nil {
			return wrapOS("write_file", err)
		}
		text = written
		return nil
	})
	return text, err
}

// EditFile edits a workspace file and claims the path for the session.
func EditFile(rt *runtime.Runtime, sessionID string, in EditFileIn) (string, error) {
	path, err := allowed(rt, in.Path)
	if err != nil {
		return "", err
	}
	session := rt.Session(sessionID)
	var text string
	err = rt.WithPath(path, func() error {
		if err := rt.EnsureClaim(session, path); err != nil {
			return err
		}
		edited, err := files.EditFile(path, in.Target, in.Replacement, in.ReplaceAll)
		if err != nil {
			return wrapOS("edit_file", err)
		}
		text = edited
		return nil
	})
	return text, err
}

// ListDir lists one directory inside the workspace.
func ListDir(rt *runtime.Runtime, raw string) (string, error) {
	path, err := allowed(rt, raw)
	if err != nil {
		return "", err
	}
	text, err := search.ListDir(path, func(child string) bool { return rt.Allowed(child) })
	if err != nil {
		return "", wrapOS("list_dir", err)
	}
	return text, nil
}

// Grep searches file contents inside the workspace.
func Grep(rt *runtime.Runtime, in GrepIn) (string, error) {
	path, err := allowed(rt, in.Path)
	if err != nil {
		return "", err
	}
	text, err := search.GrepSearch(path, in.Query, in.CaseInsensitive, in.IsRegex, func(child string) bool {
		return rt.Allowed(child)
	})
	if err != nil {
		return "", wrapOS("grep_search", err)
	}
	return text, nil
}

// Find finds names inside the workspace.
func Find(rt *runtime.Runtime, in FindIn) (string, error) {
	path, err := allowed(rt, in.Path)
	if err != nil {
		return "", err
	}
	text, err := search.FindByName(path, in.Pattern, func(child string) bool { return rt.Allowed(child) })
	if err != nil {
		return "", wrapOS("find_by_name", err)
	}
	return text, nil
}

// Run runs a shell command in the workspace.
func Run(rt *runtime.Runtime, sessionID string, in RunIn) (string, error) {
	_ = in.ToolSummary
	return runtime.RunCommand(rt, rt.Session(sessionID), in.CommandLine, in.IsDaemon, in.WaitMsBeforeAsync, in.Confirm)
}

// Manage lists or controls a background command.
func Manage(rt *runtime.Runtime, sessionID string, in ManageIn) (string, error) {
	taskID := ""
	if in.TaskID != nil {
		taskID = *in.TaskID
	}
	return runtime.ManageTask(rt, rt.Session(sessionID), in.Action, taskID, in.Input)
}

func allowed(rt *runtime.Runtime, raw string) (string, error) {
	path, err := files.Absolute(raw)
	if err != nil {
		return "", err
	}
	return rt.EnsureAllowed(path)
}

func sessionID(req *mcp.CallToolRequest) string {
	if req == nil {
		return "stateless"
	}
	session := req.GetSession()
	if session == nil || session.ID() == "" {
		return "stateless"
	}
	return session.ID()
}

func textResultRecorded(rt *runtime.Runtime, sessionID, skip, name string, args any, text string) *mcp.CallToolResult {
	capped := capToolOutput(text)
	notices := strings.TrimSpace(rt.TakeNotices(sessionID, skip))
	recorded := capped
	content := []mcp.Content{&mcp.TextContent{Text: capped}}
	if notices != "" {
		notices = capToolOutput(notices)
		recorded = capped + "\n\n" + notices
		content = append(content, &mcp.TextContent{Text: notices})
	}
	recordCall(rt, sessionID, name, args, recorded, nil)
	return &mcp.CallToolResult{Content: content}
}

func callResultRecorded(rt *runtime.Runtime, sessionID, skip, name string, args any, result Result) *mcp.CallToolResult {
	capped := capToolOutput(result.Text)
	notices := strings.TrimSpace(rt.TakeNotices(sessionID, skip))
	recorded := capped
	content := []mcp.Content{&mcp.TextContent{Text: capped}}
	if len(result.Image) > 0 {
		content = append(content, &mcp.ImageContent{Data: result.Image, MIMEType: result.ImageMIME})
	}
	if notices != "" {
		notices = capToolOutput(notices)
		recorded = capped + "\n\n" + notices
		content = append(content, &mcp.TextContent{Text: notices})
	}
	recordCall(rt, sessionID, name, args, recorded, nil)
	return &mcp.CallToolResult{Content: content}
}

func capToolOutput(text string) string {
	if len(text) <= maxToolOutputBytes {
		return text
	}
	const suffix = "\n\n<output truncated at 64 KB to protect context; narrow your query or paginate>"
	limit := maxToolOutputBytes - len(suffix)
	if limit < 0 {
		limit = 0
	}
	return trimUTF8String(text, limit) + suffix
}

func trimUTF8String(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	if maxBytes <= 0 {
		return ""
	}
	end := maxBytes
	for end > 0 && !utf8.RuneStart(s[end]) {
		end--
	}
	return s[:end]
}

func recordCall(rt *runtime.Runtime, sessionID, name string, args any, output string, err error) {
	argText := ""
	if args != nil {
		if raw, mErr := json.Marshal(args); mErr == nil {
			argText = string(raw)
		} else {
			argText = fmt.Sprint(args)
		}
	}
	if err != nil {
		rt.Record(sessionID, name, argText, err.Error(), true)
		return
	}
	rt.Record(sessionID, name, argText, output, false)
}

func boolPtr(v bool) *bool { return &v }

func readOnlyHints(title string) *mcp.ToolAnnotations {
	return &mcp.ToolAnnotations{
		Title:           title,
		ReadOnlyHint:    true,
		DestructiveHint: boolPtr(false),
		IdempotentHint:  true,
		OpenWorldHint:   boolPtr(false),
	}
}

func writeHints(title string, idempotent, openWorld bool) *mcp.ToolAnnotations {
	return &mcp.ToolAnnotations{
		Title:           title,
		ReadOnlyHint:    false,
		DestructiveHint: boolPtr(true),
		IdempotentHint:  idempotent,
		OpenWorldHint:   boolPtr(openWorld),
	}
}

func wrapOS(name string, err error) error {
	if err == nil {
		return nil
	}
	var tool *toolerr.Error
	if errors.As(err, &tool) {
		return err
	}
	var pathErr *os.PathError
	if errors.As(err, &pathErr) {
		hint := ""
		if permissionDenied(err) {
			hint = ". The path is not writable by this process"
		}
		target := pathErr.Path
		suffix := ""
		if target != "" {
			suffix = " (" + target + ")"
		}
		return toolerr.Newf("%s failed: %s%s%s", name, pathErr.Err.Error(), suffix, hint)
	}
	return toolerr.Newf("%s failed: %s", name, err.Error())
}

func itoa(n int) string { return strconv.Itoa(n) }

type propItem interface {
	schemaEntry() (string, map[string]any)
}

type prop struct {
	name string
	typ  string
	desc string
}

func (p prop) schemaEntry() (string, map[string]any) {
	return p.name, map[string]any{
		"type":        p.typ,
		"description": p.desc,
	}
}

type enumProp struct {
	name string
	typ  string
	desc string
	enum []string
}

func (p enumProp) schemaEntry() (string, map[string]any) {
	return p.name, map[string]any{
		"type":        p.typ,
		"description": p.desc,
		"enum":        p.enum,
	}
}

func schema(required []string, props ...propItem) json.RawMessage {
	properties := map[string]any{}
	for _, item := range props {
		name, entry := item.schemaEntry()
		properties[name] = entry
	}
	obj := map[string]any{
		"type":       "object",
		"properties": properties,
	}
	if len(required) > 0 {
		obj["required"] = required
	}
	raw, err := json.Marshal(obj)
	if err != nil {
		panic(err)
	}
	return raw
}
