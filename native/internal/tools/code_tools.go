package tools

import (
	"context"
	"encoding/json"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/luckfu/gemini-hands/native/internal/codemode"
	"github.com/luckfu/gemini-hands/native/internal/runtime"
)

type executeIn struct {
	Code    string `json:"code"`
	YieldMs *int   `json:"yield_time_ms,omitempty"`
}

type pollIn struct {
	ID      string `json:"execution_id"`
	YieldMs *int   `json:"yield_time_ms,omitempty"`
}

type cancelIn struct {
	ID string `json:"execution_id"`
}

// MountCode registers execute, poll_execution, and cancel_execution.
func MountCode(server *mcp.Server, rt *runtime.Runtime, mgr *codemode.Manager) {
	mcp.AddTool(server, &mcp.Tool{
		Name:        "execute",
		Description: "Run an isolated async Python-subset snippet that can await tools.* to batch many local operations in one call.",
		Annotations: writeHints("Execute Code Mode Script", false, true),
		InputSchema: schema([]string{"code"},
			prop{"code", "string", "Async Python-subset body. Each await tools.* call returns {'text': str, 'isError': bool}; e.g. res = await tools.read_file({'Path': '/abs'}); return res['text']."},
			prop{"yield_time_ms", "integer", "How long to wait before returning an execution_id."},
		),
	}, func(ctx context.Context, req *mcp.CallToolRequest, in executeIn) (*mcp.CallToolResult, any, error) {
		sid := sessionID(req)
		text, err := mgr.Start(rt, sid, in.Code, yieldOf(rt, in.YieldMs), func(session, name string, args map[string]any) (string, error) {
			return Dispatch(rt, session, name, args)
		})
		if err != nil {
			recordCall(rt, sid, "execute", in, "", err)
			return nil, nil, err
		}
		return textResultRecorded(rt, sid, "", "execute", in, text), nil, nil
	})
	mcp.AddTool(server, &mcp.Tool{
		Name:        "poll_execution",
		Description: "Wait for an execute snippet that was still running.",
		Annotations: readOnlyHints("Poll Code Mode Execution"),
		InputSchema: schema([]string{"execution_id"},
			prop{"execution_id", "string", "execution_id from execute."},
			prop{"yield_time_ms", "integer", "How long to wait."},
		),
	}, func(ctx context.Context, req *mcp.CallToolRequest, in pollIn) (*mcp.CallToolResult, any, error) {
		sid := sessionID(req)
		text, err := mgr.Poll(sid, in.ID, yieldOf(rt, in.YieldMs))
		if err != nil {
			recordCall(rt, sid, "poll_execution", in, "", err)
			return nil, nil, err
		}
		return textResultRecorded(rt, sid, "", "poll_execution", in, text), nil, nil
	})
	mcp.AddTool(server, &mcp.Tool{
		Name:        "cancel_execution",
		Description: "Cancel a running execute snippet.",
		Annotations: writeHints("Cancel Code Mode Execution", true, false),
		InputSchema: schema([]string{"execution_id"}, prop{"execution_id", "string", "execution_id from execute."}),
	}, func(ctx context.Context, req *mcp.CallToolRequest, in cancelIn) (*mcp.CallToolResult, any, error) {
		sid := sessionID(req)
		text, err := mgr.Cancel(sid, in.ID)
		if err != nil {
			recordCall(rt, sid, "cancel_execution", in, "", err)
			return nil, nil, err
		}
		return textResultRecorded(rt, sid, "", "cancel_execution", in, text), nil, nil
	})
}

func yieldOf(rt *runtime.Runtime, value *int) int {
	if value == nil {
		return rt.HoldMs
	}
	n := *value
	if n < 200 {
		n = 200
	}
	if n > rt.HoldMs {
		return rt.HoldMs
	}
	return n
}

// JSON is a helper so callers can parse execute snapshots.
func JSON(text string) map[string]any {
	var out map[string]any
	_ = json.Unmarshal([]byte(text), &out)
	return out
}
