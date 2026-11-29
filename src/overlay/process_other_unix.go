//go:build darwin || freebsd || openbsd || netbsd || dragonfly

package overlay

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

func setParentDeathSignal(*exec.Cmd) {}

func terminateProcess(process *os.Process) error {
	return process.Signal(syscall.SIGTERM)
}

func processMatches(pid int, binary string) bool {
	output, err := exec.Command("ps", "-p", strconv.Itoa(pid), "-o", "comm=").Output()
	if err != nil {
		return false
	}
	return filepath.Base(strings.TrimSpace(string(output))) == filepath.Base(binary)
}
