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
		Description: "Run an isolated async Python snippet that can await tools.* to batch many local operations in one call.",
		InputSchema: schema([]string{"code"},
			prop{"code", "string", "Async Python body. await tools.read_file({'Path': '/abs'}) and return a value."},
			prop{"yield_time_ms", "integer", "How long to wait before returning an execution_id."},
		),
	}, func(ctx context.Context, req *mcp.CallToolRequest, in executeIn) (*mcp.CallToolResult, any, error) {
		text, err := mgr.Start(rt, sessionID(req), in.Code, yieldOf(rt, in.YieldMs), func(session, name string, args map[string]any) (string, error) {
			return Dispatch(rt, session, name, args)
		})
		if err != nil {
			return nil, nil, err
		}
		return textResult(rt, sessionID(req), "", text), nil, nil
	})
	mcp.AddTool(server, &mcp.Tool{
		Name:        "poll_execution",
		Description: "Wait for an execute snippet that was still running.",
		InputSchema: schema([]string{"execution_id"},
			prop{"execution_id", "string", "execution_id from execute."},
			prop{"yield_time_ms", "integer", "How long to wait."},
		),
	}, func(ctx context.Context, req *mcp.CallToolRequest, in pollIn) (*mcp.CallToolResult, any, error) {
		text, err := mgr.Poll(sessionID(req), in.ID, yieldOf(rt, in.YieldMs))
		if err != nil {
			return nil, nil, err
		}
		return textResult(rt, sessionID(req), "", text), nil, nil
	})
	mcp.AddTool(server, &mcp.Tool{
		Name:        "cancel_execution",
		Description: "Cancel a running execute snippet.",
		InputSchema: schema([]string{"execution_id"}, prop{"execution_id", "string", "execution_id from execute."}),
	}, func(ctx context.Context, req *mcp.CallToolRequest, in cancelIn) (*mcp.CallToolResult, any, error) {
		text, err := mgr.Cancel(sessionID(req), in.ID)
		if err != nil {
			return nil, nil, err
		}
		return textResult(rt, sessionID(req), "", text), nil, nil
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
