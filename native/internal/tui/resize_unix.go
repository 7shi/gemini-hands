//go:build !windows

package tui

import (
	"os"
	"os/signal"
	"syscall"
)

func watchResize(_ int) (<-chan struct{}, func()) {
	sigCh := make(chan os.Signal, 1)
	out := make(chan struct{}, 1)
	stop := make(chan struct{})
	signal.Notify(sigCh, syscall.SIGWINCH)
	go func() {
		for {
			select {
			case <-stop:
				return
			case <-sigCh:
				select {
				case out <- struct{}{}:
				default:
				}
			}
		}
	}()
	return out, func() {
		signal.Stop(sigCh)
		close(stop)
	}
}
