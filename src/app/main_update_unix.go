//go:build !windows

package app

import (
	"io"
	"os"
	"path/filepath"
	"syscall"
)

func isStartedElevated() bool { return os.Geteuid() == 0 }

func replaceServerBinary(currentPath, stagedPath string) error {
	current, err := os.Stat(currentPath)
	if err != nil {
		return err
	}
	source, err := os.Open(stagedPath)
	if err != nil {
		return err
	}
	defer source.Close()
	temporary, err := os.CreateTemp(filepath.Dir(currentPath), ".timezones-update-")
	if err != nil {
		return err
	}
	temporaryPath := temporary.Name()
	defer os.Remove(temporaryPath)
	if _, err := io.Copy(temporary, source); err != nil {
		_ = temporary.Close()
		return err
	}
	if err := temporary.Chmod(current.Mode().Perm()); err != nil {
		_ = temporary.Close()
		return err
	}
	if err := temporary.Sync(); err != nil {
		_ = temporary.Close()
		return err
	}
	if err := temporary.Close(); err != nil {
		return err
	}
	return os.Rename(temporaryPath, currentPath)
}

func restartServerProcess() error {
	executable, err := os.Executable()
	if err != nil {
		return err
	}
	return syscall.Exec(executable, os.Args, os.Environ())
}
