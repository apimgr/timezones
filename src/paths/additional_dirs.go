package paths

import (
	"os"
	"path/filepath"
	"runtime"
)

// ServiceIdentityMarkerPath returns the root-owned marker that records which
// parts of the service identity the application created.
func ServiceIdentityMarkerPath() string {
	return filepath.Join("/var/lib", OrgName, "."+ProjectName+"-service-identity")
}

// GetCacheDir returns the OS-specific cache directory for the application.
func GetCacheDir(appName string) string {
	if directory := os.Getenv("CACHE_DIR"); directory != "" {
		return directory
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
		return filepath.Join(base, OrgName, appName, "cache")
	case "darwin":
		if isElevated() {
			return filepath.Join("/Library", "Caches", OrgName, appName)
		}
		home, _ := os.UserHomeDir()
		return filepath.Join(home, "Library", "Caches", OrgName, appName)
	default:
		if isElevated() {
			return filepath.Join("/var/cache", OrgName, appName)
		}
		if base := os.Getenv("XDG_CACHE_HOME"); base != "" {
			return filepath.Join(base, OrgName, appName)
		}
		home, _ := os.UserHomeDir()
		return filepath.Join(home, ".cache", OrgName, appName)
	}
}

// GetBackupDir returns a writable system backup path or the documented
// per-user/per-data fallback.
func GetBackupDir(appName, dataDir string) string {
	if directory := os.Getenv("BACKUP_DIR"); directory != "" {
		return directory
	}
	system, fallback := systemBackupDirectory(appName), userBackupDirectory(appName)
	if directoryWritable(system) {
		return system
	}
	if isElevated() {
		return filepath.Join(dataDir, "backup")
	}
	return fallback
}

func systemBackupDirectory(appName string) string {
	switch runtime.GOOS {
	case "windows":
		base := os.Getenv("PROGRAMDATA")
		if base == "" {
			base = filepath.Join(os.Getenv("SystemDrive"), "ProgramData")
		}
		return filepath.Join(base, "Backups", OrgName, appName)
	case "darwin":
		return filepath.Join("/Library", "Backups", OrgName, appName)
	case "freebsd", "openbsd", "netbsd":
		return filepath.Join("/var/backups", OrgName, appName)
	default:
		return filepath.Join("/mnt", "Backups", OrgName, appName)
	}
}

func userBackupDirectory(appName string) string {
	switch runtime.GOOS {
	case "windows":
		base := os.Getenv("LOCALAPPDATA")
		if base == "" {
			base = filepath.Join(os.Getenv("USERPROFILE"), "AppData", "Local")
		}
		return filepath.Join(base, "Backups", OrgName, appName)
	case "darwin":
		home, _ := os.UserHomeDir()
		return filepath.Join(home, "Library", "Backups", OrgName, appName)
	default:
		home, _ := os.UserHomeDir()
		return filepath.Join(home, ".local", "share", "Backups", OrgName, appName)
	}
}

func directoryWritable(directory string) bool {
	if err := os.MkdirAll(directory, 0700); err != nil {
		return false
	}
	probe, err := os.CreateTemp(directory, ".write-check-")
	if err != nil {
		return false
	}
	name := probe.Name()
	if err := probe.Close(); err != nil {
		_ = os.Remove(name)
		return false
	}
	return os.Remove(name) == nil
}
