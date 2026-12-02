//go:build windows

package instance

import (
	"os"
	"os/exec"
	"strconv"
	"strings"
)

const (
	sigTerm = 15
	sigKill = 9
)

func signalPID(pid int, sig int) error {
	if pid <= 0 {
		return os.ErrInvalid
	}
	if sig == 0 {
		p, err := os.FindProcess(pid)
		if err != nil {
			return err
		}
		_ = p
		out, err := exec.Command("tasklist", "/FI", "PID eq "+strconv.Itoa(pid), "/NH").Output()
		if err != nil {
			return err
		}
		if !containsPID(string(out), pid) {
			return os.ErrNotExist
		}
		return nil
	}
	return exec.Command("taskkill", "/PID", strconv.Itoa(pid), "/F").Run()
}

func containsPID(text string, pid int) bool {
	return strings.Contains(text, strconv.Itoa(pid))
}
