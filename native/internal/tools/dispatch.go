package tools

import (
	"fmt"

	"github.com/luckfu/gemini-hands/native/internal/runtime"
	"github.com/luckfu/gemini-hands/native/internal/toolerr"
)

// Dispatch runs one tool from a raw argument map. Code Mode uses this path.
func Dispatch(rt *runtime.Runtime, sessionID, name string, args map[string]any) (text string, err error) {
	defer func() {
		out := ""
		isErr := false
		if err != nil {
			out = err.Error()
			isErr = true
		} else {
			out = text
		}
		rt.Record(sessionID, name, fmt.Sprint(args), out, isErr)
	}()
	switch name {
	case "read_file":
		result, err := ReadFile(rt, sessionID, ReadFileIn{
			Path: str(args["Path"]), StartLine: optInt(args, "StartLine"),
			EndLine: optInt(args, "EndLine"), ByteOffset: optInt(args, "ByteOffset"),
		})
		if err != nil {
			return "", err
		}
		return result.Text, nil
	case "write_file":
		overwrite, err := boolArg(args, "Overwrite")
		if err != nil {
			return "", err
		}
		appendFile, err := boolArg(args, "Append")
		if err != nil {
			return "", err
		}
		return WriteFile(rt, sessionID, WriteFileIn{Path: str(args["Path"]), Content: str(args["Content"]), Overwrite: overwrite, Append: appendFile})
	case "edit_file":
		all, err := boolArg(args, "ReplaceAll")
		if err != nil {
			return "", err
		}
		return EditFile(rt, sessionID, EditFileIn{Path: str(args["Path"]), Target: str(args["Target"]), Replacement: str(args["Replacement"]), ReplaceAll: all})
	case "list_dir":
		return ListDir(rt, str(args["Path"]))
	case "grep_search":
		ci, err := boolArg(args, "CaseInsensitive")
		if err != nil {
			return "", err
		}
		re, err := boolArg(args, "IsRegex")
		if err != nil {
			return "", err
		}
		return Grep(rt, GrepIn{Path: str(args["Path"]), Query: str(args["Query"]), CaseInsensitive: ci, IsRegex: re})
	case "find_by_name":
		return Find(rt, FindIn{Path: str(args["Path"]), Pattern: str(args["Pattern"])})
	case "run_command":
		daemon, err := boolArg(args, "IsDaemon")
		if err != nil {
			return "", err
		}
		confirm, err := boolArg(args, "Confirm")
		if err != nil {
			return "", err
		}
		wait := 5000
		if args["WaitMsBeforeAsync"] != nil {
			n, err := requiredInt(args["WaitMsBeforeAsync"], "WaitMsBeforeAsync")
			if err != nil {
				return "", err
			}
			wait = n
		}
		return Run(rt, sessionID, RunIn{CommandLine: str(args["CommandLine"]), ToolSummary: str(args["toolSummary"]), WaitMsBeforeAsync: wait, IsDaemon: daemon, Confirm: confirm})
	case "manage_task":
		var taskID, input *string
		if args["TaskId"] != nil {
			s := str(args["TaskId"])
			taskID = &s
		}
		if args["Input"] != nil {
			s := str(args["Input"])
			input = &s
		}
		return Manage(rt, sessionID, ManageIn{Action: str(args["Action"]), TaskID: taskID, Input: input})
	default:
		return "", toolerr.Newf("unknown tool %s", name)
	}
}

func str(v any) string {
	if v == nil {
		return ""
	}
	if s, ok := v.(string); ok {
		return s
	}
	return fmt.Sprint(v)
}

func boolArg(args map[string]any, name string) (bool, error) {
	v, ok := args[name]
	if !ok || v == nil {
		return false, nil
	}
	b, ok := v.(bool)
	if !ok {
		return false, toolerr.Newf("%s must be a boolean", name)
	}
	return b, nil
}

func optInt(args map[string]any, name string) *int {
	v, ok := args[name]
	if !ok || v == nil {
		return nil
	}
	n, err := requiredInt(v, name)
	if err != nil {
		return nil
	}
	return &n
}

func requiredInt(v any, name string) (int, error) {
	switch n := v.(type) {
	case int:
		return n, nil
	case int64:
		return int(n), nil
	case float64:
		return int(n), nil
	default:
		return 0, toolerr.Newf("%s must be an integer", name)
	}
}
