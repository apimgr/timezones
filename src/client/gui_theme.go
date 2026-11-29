//go:build gui && (linux || darwin || windows)

package main

import (
	"context"
	"os/exec"
	"runtime"
	"strings"
	"time"
)

func systemThemeMode(configured string) string {
	switch strings.ToLower(strings.TrimSpace(configured)) {
	case "light":
		return "light"
	case "dark":
		return "dark"
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	var command *exec.Cmd
	switch runtime.GOOS {
	case "linux":
		command = exec.CommandContext(ctx, "gsettings", "get", "org.gnome.desktop.interface", "color-scheme")
	case "darwin":
		command = exec.CommandContext(ctx, "defaults", "read", "-g", "AppleInterfaceStyle")
	case "windows":
		command = exec.CommandContext(ctx, "reg", "query", `HKCU\Software\Microsoft\Windows\CurrentVersion\Themes\Personalize`, "/v", "AppsUseLightTheme")
	default:
		return "dark"
	}
	output, err := command.Output()
	if err != nil {
		if runtime.GOOS == "darwin" {
			return "light"
		}
		return "dark"
	}
	value := strings.ToLower(string(output))
	if strings.Contains(value, "prefer-light") || (strings.Contains(value, "appsuselighttheme") && strings.Contains(value, "0x1")) {
		return "light"
	}
	if strings.Contains(value, "dark") || strings.Contains(value, "0x0") {
		return "dark"
	}
	return "dark"
}
