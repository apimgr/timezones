package overlay

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

func reapStaleProcess(pidPath, binary string) {
	data, err := os.ReadFile(pidPath)
	if err != nil {
		return
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil || pid <= 1 || !processMatches(pid, binary) {
		return
	}
	process, err := os.FindProcess(pid)
	if err != nil {
		return
	}
	_ = terminateProcess(process)
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if !processMatches(pid, binary) {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	_ = process.Kill()
}

func removePIDFile(path string) error {
	err := os.Remove(path)
	if err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("remove stale process id file: %w", err)
	}
	return nil
}

func sameExecutablePath(actual, expected string) bool {
	actualPath, actualErr := filepath.EvalSymlinks(actual)
	expectedPath, expectedErr := filepath.EvalSymlinks(expected)
	if actualErr == nil && expectedErr == nil {
		return actualPath == expectedPath
	}
	return filepath.Base(actual) == filepath.Base(expected)
}

func processID(cmd *exec.Cmd) int {
	if cmd == nil || cmd.Process == nil {
		return 0
	}
	return cmd.Process.Pid
}
