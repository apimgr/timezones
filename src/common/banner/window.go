package banner

import (
	"context"
	"os"
	"sync/atomic"

	"golang.org/x/term"
)

var terminalWidth atomic.Int32

// WatchWindowSize keeps the current stdout width available to banner rendering.
func WatchWindowSize(ctx context.Context) {
	updateWindowSize()
	go watchWindowSize(ctx)
}

func updateWindowSize() {
	width, _, err := term.GetSize(int(os.Stdout.Fd()))
	if err == nil && width > 0 {
		terminalWidth.Store(int32(width))
	}
}

func currentWindowWidth() int { return int(terminalWidth.Load()) }
