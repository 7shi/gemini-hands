//go:build linux

package runtime

import (
	"context"
	"io"
	"os"
	"os/exec"
	"sync"
	"time"

	"github.com/luckfu/gemini-hands/native/internal/guard"
)

var (
	bwrapProbeOnce sync.Once
	cachedBwrapBin string
)

func sandboxAvailable() bool {
	if os.Getenv("GEMINI_HANDS_NO_SANDBOX") == "1" {
		return false
	}
	return usableBwrapPath() != ""
}

func usableBwrapPath() string {
	bwrapProbeOnce.Do(func() {
		bin, err := exec.LookPath("bwrap")
		if err != nil {
			return
		}
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, bin,
			"--ro-bind", "/", "/",
			"--dev", "/dev",
			"--proc", "/proc",
			"--tmpfs", "/tmp",
			"--die-with-parent",
			"--", "/bin/sh", "-c", "true",
		)
		cmd.Stdout = io.Discard
		cmd.Stderr = io.Discard
		if cmd.Run() == nil {
			cachedBwrapBin = bin
		}
	})
	return cachedBwrapBin
}

func sandboxName() string {
	return "bwrap"
}

func wrapSandboxCommand(cmd *exec.Cmd, workspace string, extraDenied []string) (*exec.Cmd, error) {
	bin := usableBwrapPath()
	if bin == "" {
		return cmd, nil
	}
	deny := append(guard.SensitiveRoots(), extraDenied...)
	masks := collectBwrapMasks(workspace, deny, os.Stat)
	var tail []string
	if len(cmd.Args) > 1 {
		tail = cmd.Args[1:]
	}
	args := buildBwrapArgs(workspace, masks, cmd.Path, tail)
	return exec.Command(bin, args...), nil
}
