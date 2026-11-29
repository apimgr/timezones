//go:build windows

package main

import (
	"os"
	"os/exec"
)

func reexecCLI(args []string) error {
	executable, err := os.Executable()
	if err != nil {
		return err
	}
	command := exec.Command(executable, args...)
	command.Env = os.Environ()
	command.Stdin, command.Stdout, command.Stderr = os.Stdin, os.Stdout, os.Stderr
	if err := command.Start(); err != nil {
		return err
	}
	os.Exit(0)
	return nil
}

func replaceCLIExecutable(source, destination string) error {
	return os.Rename(source, destination)
}
