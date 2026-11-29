//go:build linux

package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

func startAutomaticallyOnLoginEnabled() bool {
	path, err := linuxAutostartPath()
	if err != nil {
		return false
	}
	_, err = os.Stat(path)
	return err == nil
}

func setStartAutomaticallyOnLogin(enabled bool) error {
	path, err := linuxAutostartPath()
	if err != nil {
		return err
	}
	if !enabled {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	}
	executable, err := os.Executable()
	if err != nil {
		return err
	}
	executable, err = filepath.Abs(executable)
	if err != nil {
		return err
	}
	quoted := strings.NewReplacer("\\", "\\\\", "\"", "\\\"").Replace(executable)
	content := fmt.Sprintf("[Desktop Entry]\nType=Application\nName=%s CLI\nExec=\"%s\"\nTerminal=true\nX-GNOME-Autostart-enabled=true\n", projectName, quoted)
	return writeAutostartFile(path, []byte(content))
}

func linuxAutostartPath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("resolve user home directory: %w", err)
	}
	if home == "" {
		return "", fmt.Errorf("resolve user home directory: unavailable")
	}
	return filepath.Join(home, ".config", "autostart", projectName+"-cli.desktop"), nil
}
