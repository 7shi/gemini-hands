//go:build windows

package codemode

import (
	"os/exec"
	"strconv"
)

func setWorkerAttr(cmd *exec.Cmd) {}

func killWorker(cmd *exec.Cmd) {
	if cmd == nil || cmd.Process == nil {
		return
	}
	_ = exec.Command("taskkill", "/F", "/T", "/PID", strconv.Itoa(cmd.Process.Pid)).Run()
	_ = cmd.Process.Kill()
}
