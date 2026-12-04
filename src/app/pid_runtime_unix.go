//go:build !windows

package app

import (
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"github.com/apimgr/timezones/src/paths"
)

func preparePIDFile(runtimeConfig Config, pidEnabled bool, dataDir string) (string, func(), error) {
	pidPath := runtimeConfig.PIDFile
	if pidPath == "" {
		pidPath = strings.TrimSpace(os.Getenv("PID_FILE"))
	}
	if runtimeConfig.Listener != nil || runtimeContainer() || !pidEnabled && pidPath == "" {
		return "", nil, nil
	}
	if pidPath == "" {
		if os.Geteuid() == 0 {
			pidPath = filepath.Join("/var/run", paths.OrgName, paths.ProjectName, paths.ProjectName+".pid")
		} else {
			pidPath = filepath.Join(dataDir, paths.ProjectName+".pid")
		}
	}
	var err error
	pidPath, err = absolutePIDPath(pidPath)
	if err != nil {
		return "", nil, err
	}
	pidPath, err = paths.ResolveOwnedPath(pidPath, false, true)
	if err != nil {
		return "", nil, fmt.Errorf("resolve PID file target: %w", err)
	}
	directoryMode := os.FileMode(0755)
	if os.Geteuid() != 0 {
		directoryMode = 0700
	}
	if err := os.MkdirAll(filepath.Dir(pidPath), directoryMode); err != nil {
		return "", nil, fmt.Errorf("create PID file directory: %w", err)
	}
	if err := clearStalePIDFile(pidPath); err != nil {
		return "", nil, err
	}
	file, err := os.OpenFile(pidPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0644)
	if err != nil {
		if errors.Is(err, os.ErrExist) {
			return "", nil, fmt.Errorf("server is already running (PID file %s)", pidPath)
		}
		return "", nil, fmt.Errorf("create PID file %s: %w", pidPath, err)
	}
	if _, err := fmt.Fprintf(file, "%d\n", os.Getpid()); err != nil {
		_ = file.Close()
		_ = os.Remove(pidPath)
		return "", nil, fmt.Errorf("write PID file %s: %w", pidPath, err)
	}
	if err := file.Sync(); err != nil {
		_ = file.Close()
		_ = os.Remove(pidPath)
		return "", nil, fmt.Errorf("sync PID file %s: %w", pidPath, err)
	}
	if err := file.Close(); err != nil {
		_ = os.Remove(pidPath)
		return "", nil, fmt.Errorf("close PID file %s: %w", pidPath, err)
	}
	if err := os.Chmod(pidPath, 0644); err != nil {
		_ = os.Remove(pidPath)
		return "", nil, fmt.Errorf("set PID file permissions %s: %w", pidPath, err)
	}
	return pidPath, func() {
		contents, readErr := os.ReadFile(pidPath)
		if readErr != nil {
			if !errors.Is(readErr, os.ErrNotExist) {
				logPIDCleanupError(pidPath, readErr)
			}
			return
		}
		if strings.TrimSpace(string(contents)) != strconv.Itoa(os.Getpid()) {
			return
		}
		if removeErr := os.Remove(pidPath); removeErr != nil && !errors.Is(removeErr, os.ErrNotExist) {
			logPIDCleanupError(pidPath, removeErr)
		}
	}, nil
}

func clearStalePIDFile(pidPath string) error {
	contents, err := os.ReadFile(pidPath)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read PID file %s: %w", pidPath, err)
	}
	pid, parseErr := strconv.Atoi(strings.TrimSpace(string(contents)))
	if parseErr == nil && pid > 0 && processMatchesServer(pid) {
		return fmt.Errorf("server is already running (PID %d)", pid)
	}
	if err := os.Remove(pidPath); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove stale PID file %s: %w", pidPath, err)
	}
	return nil
}

func processMatchesServer(pid int) bool {
	process, err := os.FindProcess(pid)
	if err != nil {
		return false
	}
	if signalErr := process.Signal(syscall.Signal(0)); signalErr != nil && !errors.Is(signalErr, syscall.EPERM) {
		return false
	}
	if executable, err := os.Readlink(fmt.Sprintf("/proc/%d/exe", pid)); err == nil {
		return filepath.Base(executable) == paths.ProjectName
	}
	output, err := exec.Command("ps", "-p", strconv.Itoa(pid), "-o", "comm=").Output()
	return err == nil && filepath.Base(strings.TrimSpace(string(output))) == paths.ProjectName
}

func logPIDCleanupError(pidPath string, err error) {
	log.Printf("WARN: remove PID file %s: %v", pidPath, err)
}
