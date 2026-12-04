//go:build !windows

package app

import (
	"errors"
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
	if owner, ok := current.Sys().(*syscall.Stat_t); ok {
		if err := temporary.Chown(int(owner.Uid), int(owner.Gid)); err != nil {
			_ = temporary.Close()
			return err
		}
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

func copyInstalledBinary(sourcePath, destinationPath string) error {
	info, err := os.Lstat(sourcePath)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return errors.New("installed executable is not a regular file")
	}
	input, err := os.Open(sourcePath)
	if err != nil {
		return err
	}
	defer func() { _ = input.Close() }()
	temporary, err := os.CreateTemp(filepath.Dir(destinationPath), ".update-previous-")
	if err != nil {
		return err
	}
	temporaryPath := temporary.Name()
	defer func() { _ = os.Remove(temporaryPath) }()
	if _, err := io.Copy(temporary, input); err != nil {
		_ = temporary.Close()
		return err
	}
	if owner, ok := info.Sys().(*syscall.Stat_t); ok {
		if err := temporary.Chown(int(owner.Uid), int(owner.Gid)); err != nil {
			_ = temporary.Close()
			return err
		}
	}
	if err := temporary.Chmod(info.Mode().Perm()); err != nil {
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
	return os.Rename(temporaryPath, destinationPath)
}

func restorePreviousServerBinary(currentPath, previousPath string) error {
	info, err := os.Lstat(previousPath)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return errors.New("previous executable backup is not a regular file")
	}
	return os.Rename(previousPath, currentPath)
}

func userMayUpdateExecutable(path string) bool {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return false
	}
	owner, ok := info.Sys().(*syscall.Stat_t)
	if !ok || int(owner.Uid) != os.Geteuid() {
		return false
	}
	directory, err := os.Stat(filepath.Dir(path))
	if err != nil || directory.Mode().Perm()&0200 == 0 {
		return false
	}
	return true
}

func canRecoverPendingUpdate(path string) bool {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() {
		return false
	}
	owner, ok := info.Sys().(*syscall.Stat_t)
	return ok && int(owner.Uid) == os.Geteuid()
}

func syncUpdateDirectory(path string) error {
	directory, err := os.Open(path)
	if err != nil {
		return err
	}
	defer func() { _ = directory.Close() }()
	return directory.Sync()
}

func cleanupUpdateSwapArtifact(string) error { return nil }

func stopServerServiceForUpdate() (bool, error) { return false, nil }

func startServerServiceAfterUpdate() error { return nil }

func restartServerProcess() error {
	executable, err := os.Executable()
	if err != nil {
		return err
	}
	if resolved, resolveErr := filepath.EvalSymlinks(executable); resolveErr == nil {
		executable = resolved
	}
	args := serverRestartArguments(os.Args[1:])
	return syscall.Exec(executable, append([]string{executable}, args...), os.Environ())
}
