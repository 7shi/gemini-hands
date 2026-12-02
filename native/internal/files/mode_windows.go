//go:build windows

package files

import "os"

func createMode(existing os.FileInfo) os.FileMode {
	if existing != nil {
		return existing.Mode().Perm()
	}
	return 0o644
}
