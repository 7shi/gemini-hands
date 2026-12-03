//go:build windows

package tui

import (
	"time"

	"golang.org/x/term"
)

func watchResize(fd int) (<-chan struct{}, func()) {
	out := make(chan struct{}, 1)
	stop := make(chan struct{})
	lastW, lastH, _ := term.GetSize(fd)
	go func() {
		ticker := time.NewTicker(150 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				return
			case <-ticker.C:
				w, h, err := term.GetSize(fd)
				if err != nil {
					continue
				}
				if w != lastW || h != lastH {
					lastW, lastH = w, h
					select {
					case out <- struct{}{}:
					default:
					}
				}
			}
		}
	}()
	return out, func() {
		close(stop)
	}
}
