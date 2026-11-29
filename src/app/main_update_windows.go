//go:build windows

package app

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"

	"golang.org/x/sys/windows"
)

func isStartedElevated() bool {
	procedure := syscall.NewLazyDLL("shell32.dll").NewProc("IsUserAnAdmin")
	result, _, _ := procedure.Call()
	return result != 0
}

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
	oldPath := currentPath + ".old"
	if err := os.Remove(oldPath); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("remove previous update backup: %w", err)
	}
	if err := os.Rename(currentPath, oldPath); err != nil {
		return fmt.Errorf("rename running executable: %w", err)
	}
	if err := os.Rename(temporaryPath, currentPath); err != nil {
		if rollbackErr := os.Rename(oldPath, currentPath); rollbackErr != nil {
			return fmt.Errorf("install failed (%v) and rollback failed (%w)", err, rollbackErr)
		}
		return fmt.Errorf("install staged executable: %w", err)
	}
	oldPathWide, err := windows.UTF16PtrFromString(oldPath)
	if err != nil {
		return err
	}
	if err := windows.MoveFileEx(oldPathWide, nil, windows.MOVEFILE_DELAY_UNTIL_REBOOT); err != nil {
		return fmt.Errorf("schedule old executable removal: %w", err)
	}
	return nil
}

func restartServerProcess() error {
	executable, err := os.Executable()
	if err != nil {
		return err
	}
	command := exec.Command(executable, os.Args[1:]...)
	command.Stdin, command.Stdout, command.Stderr = os.Stdin, os.Stdout, os.Stderr
	command.Env = os.Environ()
	if err := command.Start(); err != nil {
		return err
	}
	time.Sleep(100 * time.Millisecond)
	os.Exit(0)
	return nil
}
