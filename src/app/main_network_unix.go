//go:build !windows

package app

import (
	"os"
	"os/signal"
	"runtime"
	"syscall"
)

func shutdownSignals() []os.Signal {
	signals := []os.Signal{syscall.SIGINT, syscall.SIGTERM, syscall.SIGQUIT, syscall.SIGUSR1, syscall.SIGUSR2}
	if runtime.GOOS == "linux" {
		signals = append(signals, syscall.Signal(37))
	}
	return signals
}

func ignoreReloadSignal() { signal.Ignore(syscall.SIGHUP) }

func signalAction(sig os.Signal) string {
	switch sig {
	case syscall.SIGUSR1:
		return "reopen"
	case syscall.SIGUSR2:
		return "status"
	default:
		return "shutdown"
	}
}
