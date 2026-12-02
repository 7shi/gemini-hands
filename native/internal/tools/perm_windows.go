//go:build windows

package tools

import (
	"errors"
	"os"
)

func permissionDenied(err error) bool {
	return errors.Is(err, os.ErrPermission)
}
