package app

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/apimgr/timezones/src/paths"
)

func prepareServiceInstall(cfg Config) error {
	if os.Geteuid() != 0 {
		return nil
	}
	configDir := cfg.ConfigDir
	if configDir == "" {
		configDir = paths.GetConfigDir(paths.ProjectName)
	}
	dataDir := cfg.DataDir
	if dataDir == "" {
		dataDir = paths.GetDataDir(paths.ProjectName)
	}
	cacheDir := cfg.CacheDir
	if cacheDir == "" {
		cacheDir = paths.GetCacheDir(paths.ProjectName)
	}
	logsDir := cfg.LogsDir
	if logsDir == "" {
		logsDir = paths.GetLogsDir(paths.ProjectName)
	}
	backupDir := cfg.BackupDir
	if backupDir == "" {
		backupDir = paths.GetBackupDir(paths.ProjectName, dataDir)
	}
	directories := []*string{&configDir, &dataDir, &cacheDir, &logsDir, &backupDir}
	for _, directory := range directories {
		safe, err := paths.SafeDirPath(*directory)
		if err != nil {
			return fmt.Errorf("validate service directory: %w", err)
		}
		*directory = safe
	}
	for _, directory := range append(directories, &backupDir) {
		parent := filepath.Dir(*directory)
		if !isSharedServiceParent(parent) {
			continue
		}
		if err := ensureSharedServiceParent(parent); err != nil {
			return fmt.Errorf("prepare service directory parent %s: %w", parent, err)
		}
	}
	for _, directory := range []string{configDir, dataDir, cacheDir, logsDir} {
		if err := os.MkdirAll(directory, 0755); err != nil {
			return fmt.Errorf("create service directory %s: %w", directory, err)
		}
		if err := os.Chmod(directory, 0755); err != nil {
			return fmt.Errorf("set service directory permissions %s: %w", directory, err)
		}
	}
	return prepareServiceIdentity([]string{configDir, dataDir, cacheDir, logsDir}, backupDir, dataDir)
}

func isSharedServiceParent(directory string) bool {
	for _, base := range []string{
		"/etc",
		"/var/lib",
		"/var/cache",
		"/var/log",
		"/mnt/Backups",
		"/usr/local/etc",
		"/var/db",
		"/var/backups",
		"/Library/Application Support",
		"/Library/Caches",
		"/Library/Logs",
		"/Library/Backups",
	} {
		if directory == filepath.Join(base, paths.OrgName) {
			return true
		}
	}
	return false
}

func ensureSharedServiceParent(directory string) error {
	if err := os.MkdirAll(directory, 0711); err != nil {
		return err
	}
	info, err := os.Lstat(directory)
	if err != nil {
		return err
	}
	if !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("shared service parent is not a directory")
	}
	if err := os.Chmod(directory, 0711); err != nil {
		return err
	}
	return nil
}
