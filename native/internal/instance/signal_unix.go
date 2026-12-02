//go:build unix

package instance

import "syscall"

const (
	sigTerm = syscall.SIGTERM
	sigKill = syscall.SIGKILL
)

func signalPID(pid int, sig syscall.Signal) error {
	return syscall.Kill(pid, sig)
}
