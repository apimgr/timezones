//go:build windows

package banner

import (
	"context"
	"time"
)

func watchWindowSize(ctx context.Context) {
	ticker := time.NewTicker(500 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			updateWindowSize()
		}
	}
}
