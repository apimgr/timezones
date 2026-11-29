package app

import (
	"fmt"
	"os"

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
