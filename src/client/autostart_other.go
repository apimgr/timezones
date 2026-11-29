//go:build !linux && !darwin && !windows

package main

import "errors"

func startAutomaticallyOnLoginEnabled() bool { return false }

func setStartAutomaticallyOnLogin(bool) error {
	return errors.New("automatic login startup is unavailable on this platform")
}
