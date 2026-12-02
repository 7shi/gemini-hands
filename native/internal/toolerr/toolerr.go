// Package toolerr is the error type tool handlers return to the model.
package toolerr

import "fmt"

// Error is a tool failure the model should see (MCP isError), not a protocol fault.
type Error struct {
	Msg string
}

func (e *Error) Error() string { return e.Msg }

// New returns a tool error.
func New(msg string) error { return &Error{Msg: msg} }

// Newf formats a tool error.
func Newf(format string, args ...any) error {
	return &Error{Msg: fmt.Sprintf(format, args...)}
}
