//go:build freebsd

package service

import (
	"fmt"
	"os/exec"
	"strings"
)

func deletePlatformServiceAccount(kind, name string) error {
	args := []string{"userdel", "-n", name}
	if kind == "group" {
		args = []string{"groupdel", "-n", name}
	}
	output, err := exec.Command("pw", args...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("delete service %s %q: %w: %s", kind, name, err, strings.TrimSpace(string(output)))
	}
	return nil
}
