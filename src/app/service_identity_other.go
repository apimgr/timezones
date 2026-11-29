//go:build !linux && !windows && !darwin && !freebsd

package app

import (
	"fmt"
	"os"
	"runtime"
)

func prepareServiceIdentity(_ []string, _, _ string) error {
	if os.Geteuid() == 0 {
		return fmt.Errorf("automatic service-account setup is not implemented on %s", runtime.GOOS)
	}
	return nil
}

func dropToServiceIdentity(_ []string, _, _, _ string) error {
	if os.Geteuid() == 0 {
		return fmt.Errorf("automatic service-account privilege dropping is not implemented on %s", runtime.GOOS)
	}
	return nil
}
