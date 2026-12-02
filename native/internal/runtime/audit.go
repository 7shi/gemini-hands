package runtime

import (
	"crypto/rand"
	"encoding/base64"
	"time"

	"github.com/luckfu/gemini-hands/native/internal/toolerr"
)

const approvalTTL = 5 * time.Minute

// Activity is one row on the audit page.
type Activity struct {
	At, SessionID, Tool, Args, Output string
	IsError                           bool
}

// Approval is a destructive command waiting for the owner.
type Approval struct {
	ID, SessionID, Command, Reason, Created string
	Expires                                 time.Time
	Approved                                bool
}

// RequireWebApproval makes destructive commands wait for the audit page.
func (rt *Runtime) SetWebApproval(required bool, approvalURL string) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	rt.requireWeb = required
	rt.approvalURL = approvalURL
}

// WebApproval reports whether remote approval is required.
func (rt *Runtime) WebApproval() (bool, string) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	return rt.requireWeb, rt.approvalURL
}

// Record appends an audit row.
func (rt *Runtime) Record(sessionID, tool, args, output string, isError bool) {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	rt.activity = append(rt.activity, Activity{
		At: time.Now().Format("15:04:05"), SessionID: sessionID, Tool: tool,
		Args: clip(args, 500), Output: clip(output, 1500), IsError: isError,
	})
	if len(rt.activity) > 200 {
		rt.activity = rt.activity[len(rt.activity)-200:]
	}
}

// Activity returns the newest calls last.
func (rt *Runtime) Activity() []Activity {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	out := make([]Activity, len(rt.activity))
	copy(out, rt.activity)
	return out
}

// RequestApproval stores a command the owner must approve.
func (rt *Runtime) RequestApproval(sessionID, command, reason string) Approval {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	rt.pruneApprovalsLocked()
	for _, item := range rt.approvals {
		if item.SessionID == sessionID && item.Command == command && !item.Approved {
			return item
		}
	}
	item := Approval{
		ID: secret(9), SessionID: sessionID, Command: command, Reason: reason,
		Created: time.Now().Format("15:04:05"), Expires: time.Now().Add(approvalTTL),
	}
	if rt.approvals == nil {
		rt.approvals = map[string]Approval{}
	}
	rt.approvals[item.ID] = item
	return item
}

// ConsumeApproval accepts a confirmed retry after the owner approved the same command.
func (rt *Runtime) ConsumeApproval(sessionID, command string) bool {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	rt.pruneApprovalsLocked()
	for key, item := range rt.approvals {
		if item.SessionID == sessionID && item.Command == command && item.Approved {
			delete(rt.approvals, key)
			return true
		}
	}
	return false
}

// PendingApprovals lists commands still waiting.
func (rt *Runtime) PendingApprovals() []Approval {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	rt.pruneApprovalsLocked()
	var out []Approval
	for _, item := range rt.approvals {
		if !item.Approved {
			out = append(out, item)
		}
	}
	return out
}

// DecideApproval approves or deletes a request.
func (rt *Runtime) DecideApproval(id string, approve bool) bool {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	rt.pruneApprovalsLocked()
	item, ok := rt.approvals[id]
	if !ok {
		return false
	}
	if approve {
		item.Approved = true
		item.Expires = time.Now().Add(approvalTTL)
		rt.approvals[id] = item
	} else {
		delete(rt.approvals, id)
	}
	return true
}

func (rt *Runtime) pruneApprovalsLocked() {
	now := time.Now()
	for key, item := range rt.approvals {
		if item.Expires.Before(now) {
			delete(rt.approvals, key)
		}
	}
}

func clip(text string, limit int) string {
	if len(text) <= limit {
		return text
	}
	return text[:limit] + "…"
}

func secret(n int) string {
	buf := make([]byte, n)
	_, _ = rand.Read(buf)
	return base64.RawURLEncoding.EncodeToString(buf)
}

// ApprovalError is the tool error for a command that still needs the audit page.
func ApprovalError(reason, id, where, command string) error {
	return toolerr.Newf(
		"Refused a destructive command (%s). The owner must approve request %s on the audit page (%s), then retry the same command with Confirm set to true. Command: %s",
		reason, id, where, command,
	)
}
