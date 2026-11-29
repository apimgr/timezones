//go:build windows

package main

import (
	"os"
	"path/filepath"
	"strconv"

	"golang.org/x/sys/windows/registry"
)

const windowsRunKey = `Software\Microsoft\Windows\CurrentVersion\Run`

func startAutomaticallyOnLoginEnabled() bool {
	key, err := registry.OpenKey(registry.CURRENT_USER, windowsRunKey, registry.QUERY_VALUE)
	if err != nil {
		return false
	}
	defer key.Close()
	_, _, err = key.GetStringValue(projectName + "-cli")
	return err == nil
}

func setStartAutomaticallyOnLogin(enabled bool) error {
	key, err := registry.OpenKey(registry.CURRENT_USER, windowsRunKey, registry.SET_VALUE|registry.QUERY_VALUE)
	if err != nil {
		key, _, err = registry.CreateKey(registry.CURRENT_USER, windowsRunKey, registry.SET_VALUE)
		if err != nil {
			return err
		}
	}
	defer key.Close()
	if !enabled {
		err := key.DeleteValue(projectName + "-cli")
		if err == registry.ErrNotExist {
			return nil
		}
		return err
	}
	executable, err := os.Executable()
	if err != nil {
		return err
	}
	executable, err = filepath.Abs(executable)
	if err != nil {
		return err
	}
	return key.SetStringValue(projectName+"-cli", strconv.Quote(executable))
}
