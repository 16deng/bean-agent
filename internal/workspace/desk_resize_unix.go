//go:build linux || darwin

package workspace

import (
	"os"
	"os/signal"
	"syscall"
)

func watchDeskResize() (<-chan os.Signal, func()) {
	resize := make(chan os.Signal, 1)
	signal.Notify(resize, syscall.SIGWINCH)
	return resize, func() { signal.Stop(resize) }
}
