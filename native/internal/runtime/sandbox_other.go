//go:build !darwin && !linux

package runtime

import "os/exec"

func sandboxAvailable() bool { return false }

func sandboxName() string { return "none" }

func wrapSandboxCommand(cmd *exec.Cmd, _ string, _ []string) (*exec.Cmd, error) {
	return cmd, nil
}
