//go:build !windows

package banner

import (
	"context"
	"os"
	"os/signal"
	"syscall"
)

func watchWindowSize(ctx context.Context) {
	resized := make(chan os.Signal, 1)
	signal.Notify(resized, syscall.SIGWINCH)
	defer signal.Stop(resized)
	for {
		select {
		case <-ctx.Done():
			return
		case <-resized:
			updateWindowSize()
		}
	}
}
