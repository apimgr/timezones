//go:build windows

package app

import (
	"log"
)

func maybeDaemonize(requested, listenerInjected bool) (bool, error) {
	if requested && !listenerInjected {
		log.Printf("WARN: --daemon is not supported on Windows; continuing in the foreground")
	}
	return false, nil
}

func preparePIDFile(Config, bool, string) (string, func(), error) {
	return "", nil, nil
}
