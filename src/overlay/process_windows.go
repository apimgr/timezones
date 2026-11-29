//go:build windows

package overlay

import (
	"encoding/csv"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
)

func setParentDeathSignal(*exec.Cmd) {}

func terminateProcess(process *os.Process) error {
	return process.Kill()
}

func processMatches(pid int, binary string) bool {
	output, err := exec.Command("tasklist", "/FI", "PID eq "+strconv.Itoa(pid), "/FO", "CSV", "/NH").Output()
	if err != nil {
		return false
	}
	row, err := csv.NewReader(strings.NewReader(strings.TrimSpace(string(output)))).Read()
	if err != nil || len(row) == 0 {
		return false
	}
	return strings.EqualFold(filepath.Base(row[0]), filepath.Base(binary))
}
