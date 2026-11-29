package app

import (
	"errors"
	"sync/atomic"

	"github.com/apimgr/timezones/src/config"
)

func loadCurrentConfigSnapshot(snapshot *atomic.Pointer[config.Config]) (*config.Config, error) {
	if snapshot == nil {
		return nil, errors.New("current configuration snapshot is unavailable")
	}
	current := snapshot.Load()
	if current == nil {
		return nil, errors.New("current configuration snapshot is unavailable")
	}
	return current, nil
}
