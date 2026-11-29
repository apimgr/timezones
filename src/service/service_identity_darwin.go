//go:build darwin

package service

import (
	"fmt"
	"os/exec"
	"strings"
)

func deletePlatformServiceAccount(kind, name string) error {
	path := "/Users/" + name
	if kind == "group" {
		path = "/Groups/" + name
	}
	output, err := exec.Command("dscl", ".", "-delete", path).CombinedOutput()
	if err != nil {
		return fmt.Errorf("delete service %s %q: %w: %s", kind, name, err, strings.TrimSpace(string(output)))
	}
	return nil
}
