//go:build !windows

package main

import (
	"io"
	"os"
	"path/filepath"
	"syscall"
)

func reexecCLI(args []string) error {
	executable, err := os.Executable()
	if err != nil {
		return err
	}
	return syscall.Exec(executable, append([]string{executable}, args...), os.Environ())
}

func replaceCLIExecutable(source, destination string) error {
	input, err := os.Open(source)
	if err != nil {
		return err
	}
	defer input.Close()
	temporary, err := os.CreateTemp(filepath.Dir(destination), ".timezones-cli-update-")
	if err != nil {
		return err
	}
	temporaryPath := temporary.Name()
	defer os.Remove(temporaryPath)
	if _, err := io.Copy(temporary, input); err != nil {
		_ = temporary.Close()
		return err
	}
	if err := temporary.Chmod(0755); err != nil {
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
	return os.Rename(temporaryPath, destination)
}
