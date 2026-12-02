//go:build unix

package files

import (
	"os"
	"syscall"
)

func createMode(existing os.FileInfo) os.FileMode {
	if existing != nil {
		return existing.Mode() & 0o7777
	}
	mask := syscall.Umask(0)
	syscall.Umask(mask)
	return os.FileMode(0o666) &^ os.FileMode(mask)
}
