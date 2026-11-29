package app

import (
	"time"

	"github.com/apimgr/timezones/src/common/logging"
)

func rotateConfiguredLogs(manager *logging.Manager) error {
	return manager.RotateAll(time.Now().UTC())
}
