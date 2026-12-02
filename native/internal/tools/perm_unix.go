//go:build unix

package tools

import (
	"errors"
	"os"
	"syscall"
)

func permissionDenied(err error) bool {
	return errors.Is(err, os.ErrPermission) || errors.Is(err, syscall.EPERM) || errors.Is(err, syscall.EROFS)
}
