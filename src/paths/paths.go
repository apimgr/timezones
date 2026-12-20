package paths

import (
	"os"
	"path/filepath"
	"runtime"
)

const (
	// OrgName is the organization name used for directory structure
	OrgName = "apimgr"
	// ProjectName is the name of this project
	ProjectName = "timezones"
)

// GetConfigDir returns the OS-specific configuration directory
func GetConfigDir(appName string) string {
	// Check environment variable first
	if configDir := os.Getenv("CONFIG_DIR"); configDir != "" {
		return configDir
	}

	var baseDir string

	switch runtime.GOOS {
	case "windows":
		if isElevated() {
			baseDir = os.Getenv("PROGRAMDATA")
			if baseDir == "" {
				baseDir = filepath.Join(os.Getenv("SystemDrive"), "ProgramData")
			}
			return filepath.Join(baseDir, OrgName, appName)
		}
		baseDir = os.Getenv("APPDATA")
		if baseDir == "" {
			baseDir = filepath.Join(os.Getenv("USERPROFILE"), "AppData", "Roaming")
		}
		return filepath.Join(baseDir, OrgName, appName)

	case "darwin":
		if isElevated() {
			return filepath.Join("/Library", "Application Support", OrgName, appName)
		}
		homeDir, _ := os.UserHomeDir()
		return filepath.Join(homeDir, "Library", "Application Support", OrgName, appName)

	default:
		if runtime.GOOS == "freebsd" || runtime.GOOS == "openbsd" || runtime.GOOS == "netbsd" {
			if isElevated() {
				return filepath.Join("/usr/local/etc", OrgName, appName)
			}
		}
		// Linux/Unix: Check if running as root
		if isElevated() {
			// Root user: /etc/orgname/appname
			return filepath.Join("/etc", OrgName, appName)
		}
		// Regular user: ~/.config/orgname/appname
		if xdgConfig := os.Getenv("XDG_CONFIG_HOME"); xdgConfig != "" {
			return filepath.Join(xdgConfig, OrgName, appName)
		}
		homeDir, _ := os.UserHomeDir()
		return filepath.Join(homeDir, ".config", OrgName, appName)
	}
}

// GetDataDir returns the OS-specific data directory
func GetDataDir(appName string) string {
	// Check environment variable first
	if dataDir := os.Getenv("DATA_DIR"); dataDir != "" {
		return dataDir
	}

	var baseDir string

	switch runtime.GOOS {
	case "windows":
		if isElevated() {
			baseDir = os.Getenv("PROGRAMDATA")
			if baseDir == "" {
				baseDir = filepath.Join(os.Getenv("SystemDrive"), "ProgramData")
			}
			return filepath.Join(baseDir, OrgName, appName, "data")
		}
		baseDir = os.Getenv("LOCALAPPDATA")
		if baseDir == "" {
			baseDir = filepath.Join(os.Getenv("USERPROFILE"), "AppData", "Local")
		}
		return filepath.Join(baseDir, OrgName, appName)

	case "darwin":
		if isElevated() {
			return filepath.Join("/Library", "Application Support", OrgName, appName, "data")
		}
		homeDir, _ := os.UserHomeDir()
		return filepath.Join(homeDir, "Library", "Application Support", OrgName, appName)

	default:
		if runtime.GOOS == "freebsd" || runtime.GOOS == "openbsd" || runtime.GOOS == "netbsd" {
			if isElevated() {
				return filepath.Join("/var/db", OrgName, appName)
			}
		}
		// Linux/Unix: Check if running as root
		if isElevated() {
			// Root user: /var/lib/orgname/appname
			return filepath.Join("/var/lib", OrgName, appName)
		}
		// Regular user: ~/.local/share/orgname/appname
		if xdgData := os.Getenv("XDG_DATA_HOME"); xdgData != "" {
			return filepath.Join(xdgData, OrgName, appName)
		}
		homeDir, _ := os.UserHomeDir()
		return filepath.Join(homeDir, ".local", "share", OrgName, appName)
	}
}

// GetLogsDir returns the OS-specific logs directory
func GetLogsDir(appName string) string {
	// Check environment variable first
	if logsDir := os.Getenv("LOG_DIR"); logsDir != "" {
		return logsDir
	}

	switch runtime.GOOS {
	case "windows":
		base := os.Getenv("LOCALAPPDATA")
		if isElevated() {
			base = os.Getenv("PROGRAMDATA")
		}
		if base == "" {
			base = filepath.Join(os.Getenv("USERPROFILE"), "AppData", "Local")
		}
		return filepath.Join(base, OrgName, appName, "logs")

	case "darwin":
		// macOS: ~/Library/Logs/OrgName/AppName
		homeDir, _ := os.UserHomeDir()
		if isElevated() {
			return filepath.Join("/Library", "Logs", OrgName, appName)
		}
		return filepath.Join(homeDir, "Library", "Logs", OrgName, appName)

	default:
		if runtime.GOOS == "freebsd" || runtime.GOOS == "openbsd" || runtime.GOOS == "netbsd" {
			if isElevated() {
				return filepath.Join("/var/log", OrgName, appName)
			}
			homeDir, _ := os.UserHomeDir()
			return filepath.Join(homeDir, ".local", "log", OrgName, appName)
		}
		// Linux/Unix: Check if running as root
		if isElevated() {
			// Root user: /var/log/orgname/appname
			return filepath.Join("/var/log", OrgName, appName)
		}
		// Regular user: ~/.local/log/orgname/appname
		homeDir, _ := os.UserHomeDir()
		return userLogsDirectory(homeDir, appName)
	}
}

func userLogsDirectory(homeDir, appName string) string {
	return filepath.Join(homeDir, ".local", "log", OrgName, appName)
}

// EnsureDir creates a directory if it doesn't exist
func EnsureDir(path string) error {
	return os.MkdirAll(path, 0755)
}
