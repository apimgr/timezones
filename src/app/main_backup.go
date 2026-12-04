package app

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log"
	"net/url"
	"os"
	"os/user"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/apimgr/timezones/src/backup"
	"github.com/apimgr/timezones/src/config"
	"github.com/apimgr/timezones/src/database"
	"github.com/apimgr/timezones/src/paths"
	"github.com/apimgr/timezones/src/server"
	"golang.org/x/term"
	"gopkg.in/yaml.v3"
)

const backupOperationTimeout = 30 * time.Minute

type manualBackupOptions struct {
	filename    string
	includeSSL  bool
	includeData bool
}

// runBackupMaintenance runs the CLI-only backup and restore commands.
func runBackupMaintenance(command, configDir, dataDir, backupDir string, arguments []string) error {
	if command == "backup" && len(arguments) > 0 && arguments[0] == "test" {
		command = "test"
		arguments = arguments[1:]
	}
	if command != "backup" && command != "restore" && command != "test" {
		return errors.New("usage: --maintenance backup [filename] [--include-ssl] [--include-data] | restore <file> | test <file>")
	}
	var backupOptions manualBackupOptions
	if command == "backup" {
		var err error
		backupOptions, err = parseManualBackupOptions(arguments)
		if err != nil {
			return err
		}
	} else if command == "restore" && len(arguments) != 1 || command == "test" && len(arguments) > 1 {
		return errors.New("usage: --maintenance restore <backup-file> | backup test [file]")
	}
	configDir, dataDir, backupDir, err := normalizeBackupDirectories(configDir, dataDir, backupDir)
	if err != nil {
		return err
	}
	legacySecrets := map[string]string{}
	secretEvents := make([]string, 0)
	config.SetFirstStartDisclosure(func(token string) { fmt.Printf("Operator token (copy it now): %s\n", token) })
	config.SetLegacySecretImporter(func(name string, value any) error {
		legacySecrets[name] = fmt.Sprint(value)
		return nil
	})
	config.SetAuditSecretGeneratedWriter(func(event, key string) { secretEvents = append(secretEvents, event+"\x00"+key) })
	defer func() {
		config.SetFirstStartDisclosure(nil)
		config.SetLegacySecretImporter(nil)
		config.SetAuditSecretGeneratedWriter(nil)
	}()
	cfg, err := config.Load(filepath.Join(configDir, "server.yml"))
	if err != nil {
		return fmt.Errorf("load configuration: %w", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), backupOperationTimeout)
	defer cancel()
	if command == "backup" {
		err := createManualBackup(ctx, cfg, configDir, dataDir, backupDir, backupOptions, legacySecrets, secretEvents)
		if err != nil {
			if auditErr := recordBackupAudit(ctx, cfg, dataDir, "backup.failed", "manual", map[string]string{"verified": "false"}); auditErr != nil {
				log.Printf("WARN: backup failure audit event could not be written: %v", auditErr)
			}
		}
		return err
	}
	inputPath := ""
	if len(arguments) == 1 {
		inputPath = arguments[0]
	} else if command == "test" {
		password := nestedConfigString(cfg.Values, "server", "backup", "encryption_password")
		if unreadableBackupPassword(password) {
			return errors.New("backup.password_unreadable")
		}
		inputPath, err = newestBackupPath(ctx, backupDir, password)
		if err != nil {
			return err
		}
	}
	err = restoreManualBackup(ctx, command, cfg, configDir, dataDir, backupDir, inputPath, legacySecrets, secretEvents)
	if err != nil {
		action := "backup.restore_failed"
		if command == "test" {
			action = "backup.verification_failed"
		}
		if auditErr := recordBackupAudit(ctx, cfg, dataDir, action, filepath.Base(inputPath), map[string]string{"verified": "false"}); auditErr != nil {
			log.Printf("WARN: backup failure audit event could not be written: %v", auditErr)
		}
	}
	return err
}

func newestBackupPath(ctx context.Context, directory, password string) (string, error) {
	entries, err := os.ReadDir(directory)
	if err != nil {
		return "", fmt.Errorf("list backups: %w", err)
	}
	var newestPath string
	var newestTime time.Time
	for _, entry := range entries {
		if entry.IsDir() || !isProjectBackupName(entry.Name()) {
			continue
		}
		path := filepath.Join(directory, entry.Name())
		info, err := entry.Info()
		if err != nil {
			continue
		}
		snapshot := info.ModTime().UTC()
		if data, readErr := os.ReadFile(path); readErr == nil {
			if archive, openErr := backup.Open(ctx, data, password, backup.Limits{}); openErr == nil {
				if parsed, parseErr := time.Parse(time.RFC3339, archive.Manifest.SnapshotAt); parseErr == nil {
					snapshot = parsed
				}
			}
		}
		if newestPath == "" || snapshot.After(newestTime) {
			newestPath, newestTime = path, snapshot
		}
	}
	if newestPath == "" {
		return "", errors.New("no backup archives were found")
	}
	return newestPath, nil
}

func parseManualBackupOptions(arguments []string) (manualBackupOptions, error) {
	var options manualBackupOptions
	for _, argument := range arguments {
		switch argument {
		case "--include-ssl":
			options.includeSSL = true
		case "--include-data":
			options.includeData = true
		default:
			if strings.HasPrefix(argument, "-") {
				return manualBackupOptions{}, fmt.Errorf("unknown backup option %q", argument)
			}
			if options.filename != "" {
				return manualBackupOptions{}, errors.New("backup accepts at most one filename")
			}
			options.filename = argument
		}
	}
	return options, nil
}

func normalizeBackupDirectories(configDir, dataDir, backupDir string) (string, string, string, error) {
	if configDir == "" {
		configDir = os.Getenv("CONFIG_DIR")
	}
	if configDir == "" {
		configDir = paths.GetConfigDir("timezones")
	}
	if dataDir == "" {
		dataDir = os.Getenv("DATA_DIR")
	}
	if dataDir == "" {
		dataDir = paths.GetDataDir("timezones")
	}
	var err error
	configDir, err = paths.SafeDirPath(configDir)
	if err != nil {
		return "", "", "", fmt.Errorf("invalid config directory: %w", err)
	}
	dataDir, err = paths.SafeDirPath(dataDir)
	if err != nil {
		return "", "", "", fmt.Errorf("invalid data directory: %w", err)
	}
	if backupDir == "" {
		backupDir = os.Getenv("BACKUP_DIR")
	}
	if backupDir == "" {
		backupDir = paths.GetBackupDir("timezones", dataDir)
	}
	backupDir, err = paths.SafeDirPath(backupDir)
	if err != nil {
		return "", "", "", fmt.Errorf("invalid backup directory: %w", err)
	}
	return configDir, dataDir, backupDir, nil
}

func createManualBackup(ctx context.Context, cfg *config.Config, configDir, dataDir, backupDir string, options manualBackupOptions, legacySecrets map[string]string, secretEvents []string) error {
	if err := ensureWritableBackupDirectory(backupDir); err != nil {
		return err
	}
	if err := os.MkdirAll(backupDir, backupDirectoryMode()); err != nil {
		return backupDirectoryError(backupDir, err)
	}
	if err := os.Chmod(backupDir, backupDirectoryMode()); err != nil {
		return backupDirectoryError(backupDir, err)
	}
	if err := backupWriteProbe(backupDir); err != nil {
		return backupDirectoryError(backupDir, err)
	}
	password := nestedConfigString(cfg.Values, "server", "backup", "encryption_password")
	if unreadableBackupPassword(password) {
		return errors.New("backup.password_unreadable")
	}
	if complianceModeEnabled(cfg.Values) && password == "" {
		return errors.New("backup is disabled by compliance mode; set server.backup.encryption_password in secrets.yml")
	}
	if password == "" {
		fmt.Fprintln(os.Stderr, "WARNING: backup encryption is not configured. Set server.backup.encryption_password in secrets.yml to encrypt this backup.")
	}
	tempDir, err := newBackupTempDir()
	if err != nil {
		return fmt.Errorf("create private backup workspace: %w", err)
	}
	defer os.RemoveAll(tempDir)
	files, err := collectBackupFiles(ctx, cfg, configDir, dataDir, tempDir, options)
	if err != nil {
		return fmt.Errorf("collect backup contents: %w", err)
	}
	files, err = openAndPersistBackupDatabase(ctx, cfg, dataDir, tempDir, files, legacySecrets, secretEvents)
	if err != nil {
		return err
	}
	if len(files) == 0 {
		return errors.New("backup has no files")
	}
	createdAt := time.Now().UTC()
	archive, manifest, err := backup.Create(ctx, backup.CreateOptions{
		Files: files, AppVersion: Version, CreatedBy: "operator", CreatedAt: createdAt,
		SnapshotAt: createdAt, Password: password,
	})
	if err != nil {
		return fmt.Errorf("create backup archive: %w", err)
	}
	outputPath, err := resolveBackupOutput(backupDir, options.filename, createdAt, password != "")
	if err != nil {
		return err
	}
	if err := writeBackupExclusive(outputPath, archive); err != nil {
		return fmt.Errorf("write backup: %w", err)
	}
	verified, err := verifyCreatedBackup(ctx, cfg, archive, password, files, tempDir)
	if err != nil {
		_ = os.Remove(outputPath)
		_ = syncDirectory(filepath.Dir(outputPath))
		return fmt.Errorf("backup verification failed; failed file removed: %w", err)
	}
	if verified.Manifest.Checksum != manifest.Checksum || verified.Manifest.Type != "full" {
		_ = os.Remove(outputPath)
		return errors.New("backup verification failed; manifest mismatch")
	}
	if err := syncDirectory(filepath.Dir(outputPath)); err != nil {
		_ = os.Remove(outputPath)
		return fmt.Errorf("sync backup directory: %w", err)
	}
	fingerprint := sha256.Sum256(archive)
	if err := recordBackupAudit(ctx, cfg, dataDir, "backup.created", filepath.Base(outputPath), map[string]string{
		"filename": filepath.Base(outputPath), "size": fmt.Sprint(len(archive)), "encrypted": fmt.Sprint(password != ""),
		"verified": "true", "sha256": hex.EncodeToString(fingerprint[:]),
	}); err != nil {
		log.Printf("WARN: backup audit event failed for %s: %v", filepath.Base(outputPath), err)
	}
	if err := cleanupScheduledBackups(ctx, cfg, dataDir, backupDir, password); err != nil {
		log.Printf("WARN: backup retention cleanup failed: %v", err)
	}
	fmt.Printf("Backup created and verified: %s\n", outputPath)
	return nil
}

func collectBackupFiles(ctx context.Context, cfg *config.Config, configDir, dataDir, tempDir string, options manualBackupOptions) ([]backup.File, error) {
	files := make(map[string]backup.File)
	add := func(name string, data []byte, mode os.FileMode, modified time.Time) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		name = filepath.ToSlash(filepath.Clean(name))
		if name == "." || strings.HasPrefix(name, "../") || filepath.IsAbs(name) {
			return fmt.Errorf("unsafe archive path %q", name)
		}
		if _, exists := files[name]; exists {
			return fmt.Errorf("duplicate archive path %q", name)
		}
		files[name] = backup.File{Path: name, Data: append([]byte(nil), data...), Mode: uint32(mode.Perm()), ModTime: modified}
		return nil
	}
	serverConfig := filepath.Join(configDir, "server.yml")
	if err := addFileFromDisk(add, "server.yml", serverConfig, false); err != nil {
		return nil, err
	}
	for _, directory := range []string{"server.d", "assets", "template"} {
		if err := collectDirectory(ctx, add, filepath.Join(configDir, directory), directory); err != nil {
			return nil, err
		}
	}
	for _, name := range []string{"security/pgp.pub.asc", "security/pgp.priv.asc.enc", "security/keyservers.state"} {
		if err := addFileFromDisk(add, name, filepath.Join(configDir, filepath.FromSlash(name)), true); err != nil {
			return nil, err
		}
	}
	secretsPath := filepath.Join(configDir, "secrets.yml")
	if info, err := os.Lstat(secretsPath); err == nil {
		if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
			return nil, fmt.Errorf("secrets file is not a regular file: %s", secretsPath)
		}
		content, err := os.ReadFile(secretsPath)
		if err != nil {
			return nil, err
		}
		content, err = blankServerToken(content)
		if err != nil {
			return nil, fmt.Errorf("prepare secret backup copy: %w", err)
		}
		if err := add("secrets.yml", content, 0600, info.ModTime()); err != nil {
			return nil, err
		}
	} else if !os.IsNotExist(err) {
		return nil, err
	}
	if options.includeSSL {
		if err := collectDirectory(ctx, add, filepath.Join(configDir, "ssl"), "ssl"); err != nil {
			return nil, err
		}
	}
	if err := collectReferencedConnectionTLS(ctx, add, cfg, configDir); err != nil {
		return nil, err
	}
	if err := collectExternalServerTLS(ctx, add, cfg, configDir); err != nil {
		return nil, err
	}
	if options.includeData {
		mainDB, _, err := configuredDatabaseFile(cfg, dataDir)
		if err != nil {
			return nil, err
		}
		cacheDB := configuredCacheFile(cfg, dataDir)
		err = collectDataDirectory(ctx, add, dataDir, mainDB, cacheDB)
		if err != nil {
			return nil, err
		}
	}
	_ = tempDir
	result := make([]backup.File, 0, len(files))
	for _, file := range files {
		result = append(result, file)
	}
	sort.Slice(result, func(i, j int) bool { return result[i].Path < result[j].Path })
	return result, nil
}

func addFileFromDisk(add func(string, []byte, os.FileMode, time.Time) error, archivePath, sourcePath string, missingAllowed bool) error {
	info, err := os.Lstat(sourcePath)
	if err != nil {
		if missingAllowed && os.IsNotExist(err) {
			return nil
		}
		return err
	}
	if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("backup source is not a regular file: %s", sourcePath)
	}
	content, err := os.ReadFile(sourcePath)
	if err != nil {
		return err
	}
	return add(archivePath, content, info.Mode(), info.ModTime())
}

func collectDirectory(ctx context.Context, add func(string, []byte, os.FileMode, time.Time) error, source, archivePrefix string) error {
	rootInfo, err := os.Lstat(source)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if !rootInfo.IsDir() || rootInfo.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("backup directory is not a directory: %s", source)
	}
	return filepath.WalkDir(source, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if path == source {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if entry.Type()&os.ModeSymlink != 0 {
			return nil
		}
		if info.IsDir() {
			return nil
		}
		if !info.Mode().IsRegular() {
			return nil
		}
		relative, err := filepath.Rel(source, path)
		if err != nil {
			return err
		}
		content, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return add(filepath.ToSlash(filepath.Join(archivePrefix, relative)), content, info.Mode(), info.ModTime())
	})
}

func collectDataDirectory(ctx context.Context, add func(string, []byte, os.FileMode, time.Time) error, root, mainDB, cacheDB string) error {
	rootInfo, err := os.Lstat(root)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if !rootInfo.IsDir() || rootInfo.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("data directory is not a directory: %s", root)
	}
	return filepath.WalkDir(root, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if path == root {
			return nil
		}
		if entry.Type()&os.ModeSymlink != 0 {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if info.IsDir() || !info.Mode().IsRegular() {
			return nil
		}
		cleanPath, err := filepath.Abs(path)
		if err != nil {
			return err
		}
		if cleanPath == mainDB || cleanPath == cacheDB || cleanPath == mainDB+"-wal" || cleanPath == mainDB+"-shm" || cleanPath == cacheDB+"-wal" || cleanPath == cacheDB+"-shm" {
			return nil
		}
		relative, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		content, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return add(filepath.ToSlash(filepath.Join("data", relative)), content, info.Mode(), info.ModTime())
	})
}

func blankServerToken(data []byte) ([]byte, error) {
	var values map[string]any
	if err := yaml.Unmarshal(data, &values); err != nil {
		return nil, err
	}
	if values == nil {
		values = map[string]any{}
	}
	server, ok := values["server"].(map[string]any)
	if !ok {
		server = map[string]any{}
		values["server"] = server
	}
	server["token"] = ""
	return yaml.Marshal(values)
}

func collectReferencedConnectionTLS(ctx context.Context, add func(string, []byte, os.FileMode, time.Time) error, cfg *config.Config, configDir string) error {
	for _, key := range []string{"tls_ca", "tls_cert", "tls_key"} {
		value := nestedConfigString(cfg.Values, "server", "cache", key)
		if value == "" {
			value = nestedConfigString(cfg.Values, "server", "database", "cache", key)
		}
		if value == "" {
			continue
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		path, archivePath, err := referencedTLSPath(configDir, value)
		if err != nil {
			return err
		}
		if err := addFileFromDisk(add, archivePath, path, false); err != nil {
			return fmt.Errorf("include referenced TLS file %s: %w", key, err)
		}
	}
	return nil
}

func collectExternalServerTLS(ctx context.Context, add func(string, []byte, os.FileMode, time.Time) error, cfg *config.Config, configDir string) error {
	sslDir, err := filepath.Abs(filepath.Join(configDir, "ssl"))
	if err != nil {
		return err
	}
	for _, role := range []string{"cert", "key"} {
		value := nestedConfigString(cfg.Values, "server", "ssl", role)
		if value == "" {
			continue
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		source := value
		if !filepath.IsAbs(source) {
			source = filepath.Join(configDir, source)
		}
		source, err = filepath.Abs(source)
		if err != nil {
			return err
		}
		relative, relErr := filepath.Rel(sslDir, source)
		insideSSL := relErr == nil && relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator))
		if insideSSL {
			continue
		}
		name := filepath.Base(source)
		if name == "." || name == string(filepath.Separator) {
			return fmt.Errorf("invalid external TLS file path for server.ssl.%s", role)
		}
		if err := addFileFromDisk(add, filepath.ToSlash(filepath.Join("ssl-external", role, name)), source, false); err != nil {
			return fmt.Errorf("include external TLS file for server.ssl.%s: %w", role, err)
		}
	}
	return nil
}

func referencedTLSPath(configDir, value string) (string, string, error) {
	sslDir := filepath.Join(configDir, "ssl")
	source := value
	if !filepath.IsAbs(source) {
		source = filepath.Join(sslDir, source)
	}
	source, err := filepath.Abs(source)
	if err != nil {
		return "", "", err
	}
	root, err := filepath.Abs(sslDir)
	if err != nil {
		return "", "", err
	}
	relative, err := filepath.Rel(root, source)
	if err != nil || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) || filepath.IsAbs(relative) {
		return "", "", errors.New("connection TLS paths must remain inside config_dir/ssl")
	}
	return source, filepath.ToSlash(filepath.Join("ssl", relative)), nil
}

func configuredDatabaseFile(cfg *config.Config, dataDir string) (string, bool, error) {
	databaseSettings := cfg.Server.Database
	driver, _ := databaseSettings["driver"].(string)
	connection, _ := databaseSettings["url"].(string)
	if driver == "" {
		driver = "sqlite"
	}
	if driver == "libsql" || driver == "turso" {
		return configuredCacheFile(cfg, dataDir), true, nil
	}
	if connection == "" {
		directory, err := resolveDatabaseDir(dataDir, os.Getenv("DATABASE_DIR"))
		if err != nil {
			return "", false, err
		}
		connection = filepath.Join(directory, "server.db")
	} else {
		connection = strings.TrimPrefix(connection, "file:")
		if index := strings.IndexByte(connection, '?'); index >= 0 {
			connection = connection[:index]
		}
	}
	absolute, err := filepath.Abs(connection)
	return absolute, false, err
}

func configuredCacheFile(cfg *config.Config, dataDir string) string {
	if !configBoolValue(cfg.Values, "server", "database", "cache", "enabled") {
		return ""
	}
	cachePath := nestedConfigString(cfg.Values, "server", "database", "cache", "path")
	if cachePath == "" {
		cachePath = filepath.Join(dataDir, "db", "cache.db")
	} else if !filepath.IsAbs(cachePath) {
		cachePath = filepath.Join(dataDir, cachePath)
	}
	abs, err := filepath.Abs(cachePath)
	if err != nil {
		return cachePath
	}
	return abs
}

func openAndPersistBackupDatabase(ctx context.Context, cfg *config.Config, dataDir, tempDir string, files []backup.File, legacySecrets map[string]string, secretEvents []string) ([]backup.File, error) {
	databasePath, isRemote, err := configuredDatabaseFile(cfg, dataDir)
	if err != nil {
		return nil, fmt.Errorf("resolve database path: %w", err)
	}
	if isRemote {
		cachePath := databasePath
		if cachePath == "" {
			log.Printf("INFO: remote database backup omitted; driver=%s", nestedConfigString(cfg.Values, "server", "database", "driver"))
			return files, nil
		}
		if _, err := os.Stat(cachePath); err != nil {
			if os.IsNotExist(err) {
				log.Printf("INFO: remote database backup omitted; driver=%s", nestedConfigString(cfg.Values, "server", "database", "driver"))
				return files, nil
			}
			return nil, err
		}
		store, err := database.Open(ctx, database.Options{Driver: "sqlite", Path: cachePath})
		if err != nil {
			return nil, fmt.Errorf("open local database cache: %w", err)
		}
		defer store.Close()
		return addDatabaseSnapshot(ctx, store, tempDir, files, "local database cache")
	}
	if _, err := os.Stat(databasePath); err != nil {
		if os.IsNotExist(err) {
			return files, nil
		}
		return nil, err
	}
	store, err := openDatabase(cfg, dataDir, legacySecrets)
	if err != nil {
		return nil, fmt.Errorf("open database for backup: %w", err)
	}
	defer func() {
		if err := store.Close(); err != nil {
			log.Printf("WARN: database close after backup failed: %v", err)
		}
	}()
	for _, event := range secretEvents {
		parts := strings.SplitN(event, "\x00", 2)
		if len(parts) == 2 {
			if err := writeSecretAuditEvent(store, cfg, parts[0], parts[1]); err != nil {
				return nil, fmt.Errorf("audit generated secret: %w", err)
			}
		}
	}
	return addDatabaseSnapshot(ctx, store, tempDir, files, "database")
}

type scheduledFullBackup struct {
	path     string
	data     []byte
	manifest backup.Manifest
}

func createScheduledBackup(ctx context.Context, cfg *config.Config, configDir, dataDir, backupDir, kind string, legacySecrets map[string]string, secretEvents []string) (resultErr error) {
	defer func() {
		if resultErr != nil {
			if auditErr := recordBackupAudit(context.Background(), cfg, dataDir, "backup.failed", kind, map[string]string{"error": resultErr.Error()}); auditErr != nil {
				log.Printf("WARN: scheduled backup failure audit event could not be written: %v", auditErr)
			}
		}
	}()
	if kind != "daily" && kind != "hourly" {
		return fmt.Errorf("unknown scheduled backup kind %q", kind)
	}
	if err := ensureWritableBackupDirectory(backupDir); err != nil {
		return err
	}
	if err := os.MkdirAll(backupDir, backupDirectoryMode()); err != nil {
		return backupDirectoryError(backupDir, err)
	}
	if err := os.Chmod(backupDir, backupDirectoryMode()); err != nil {
		return backupDirectoryError(backupDir, err)
	}
	if err := backupWriteProbe(backupDir); err != nil {
		return backupDirectoryError(backupDir, err)
	}
	password := nestedConfigString(cfg.Values, "server", "backup", "encryption_password")
	if unreadableBackupPassword(password) {
		return errors.New("backup.password_unreadable")
	}
	if complianceModeEnabled(cfg.Values) && password == "" {
		return errors.New("backup is disabled by compliance mode; set server.backup.encryption_password in secrets.yml")
	}
	extension := ".tar.gz"
	if password != "" {
		extension += ".enc"
	}
	base, err := latestFullBackup(ctx, backupDir, password)
	if err != nil {
		log.Printf("WARN: scheduled backup has no usable incremental base: %v", err)
	}
	if kind == "daily" {
		capacity, free, statErr := backupVolumeStats(backupDir)
		if statErr != nil {
			return fmt.Errorf("inspect backup volume: %w", statErr)
		}
		threshold := configInt(nestedConfigValue(cfg.Values, "server", "maintenance", "cleanup", "disk_threshold"))
		if threshold < 1 || threshold > 100 {
			threshold = 90
		}
		usage := uint64(0)
		if capacity > 0 {
			usage = (capacity - free) * 100 / capacity
		}
		latestSize := int64(0)
		if base != nil {
			if info, statErr := os.Stat(base.path); statErr == nil {
				latestSize = info.Size()
			}
		}
		if latestSize > 0 && free < uint64(latestSize)*2 || usage > uint64(threshold) {
			details := map[string]string{"free_bytes": strconv.FormatUint(free, 10), "disk_usage_percent": strconv.FormatUint(usage, 10), "threshold_percent": strconv.Itoa(threshold)}
			log.Printf("ERROR: backup.skipped_disk_full free=%d usage=%d%% threshold=%d%%", free, usage, threshold)
			if auditErr := recordBackupAudit(ctx, cfg, dataDir, "backup.skipped_disk_full", "scheduled", details); auditErr != nil {
				log.Printf("WARN: backup disk-pressure audit event could not be written: %v", auditErr)
			}
			return errors.New("backup skipped: insufficient free space or backup volume exceeds the configured disk threshold")
		}
	}
	t0 := time.Now().UTC()
	tempDir, err := newBackupTempDir()
	if err != nil {
		return fmt.Errorf("create private backup workspace: %w", err)
	}
	defer os.RemoveAll(tempDir)
	databaseFiles, err := openAndPersistBackupDatabase(ctx, cfg, dataDir, tempDir, nil, legacySecrets, secretEvents)
	if err != nil {
		return err
	}
	files, err := collectBackupFiles(ctx, cfg, configDir, dataDir, tempDir, manualBackupOptions{includeSSL: true, includeData: true})
	if err != nil {
		return fmt.Errorf("collect backup contents: %w", err)
	}
	files = append(files, databaseFiles...)
	if len(files) == 0 {
		return errors.New("backup has no files")
	}
	if kind == "hourly" {
		if base == nil {
			return nil
		}
		if err := writeScheduledIncremental(ctx, cfg, dataDir, backupDir, "timezones-hourly"+extension, files, t0, password, base, tempDir); err != nil {
			return err
		}
		return cleanupScheduledBackups(ctx, cfg, dataDir, backupDir, password)
	}
	if base != nil {
		if err := writeScheduledIncremental(ctx, cfg, dataDir, backupDir, "timezones-daily"+extension, files, t0, password, base, tempDir); err != nil {
			return err
		}
	}
	archive, manifest, err := backup.Create(ctx, backup.CreateOptions{
		Files: files, AppVersion: Version, CreatedBy: "scheduler", CreatedAt: t0, SnapshotAt: t0, Password: password,
	})
	if err != nil {
		return fmt.Errorf("create scheduled full backup: %w", err)
	}
	verified, err := verifyCreatedBackup(ctx, cfg, archive, password, files, tempDir)
	if err != nil {
		return fmt.Errorf("scheduled full backup verification failed: %w", err)
	}
	if verified.Manifest.Checksum != manifest.Checksum {
		return errors.New("scheduled full backup verification failed: manifest mismatch")
	}
	name := "timezones_backup_" + t0.Format("2006-01-02") + extension
	path := filepath.Join(backupDir, name)
	if _, statErr := os.Lstat(path); statErr == nil {
		name = "timezones_backup_" + t0.Format("2006-01-02_150405") + extension
		path = filepath.Join(backupDir, name)
	} else if !os.IsNotExist(statErr) {
		return fmt.Errorf("inspect scheduled backup path: %w", statErr)
	}
	if err := writeBackupExclusive(path, archive); err != nil {
		return fmt.Errorf("write scheduled full backup: %w", err)
	}
	persisted, err := readBackupFile(path, backup.DefaultLimits().MaxArchiveSize)
	if err != nil {
		_ = os.Remove(path)
		return fmt.Errorf("read scheduled full backup for verification: %w", err)
	}
	persistedArchive, err := verifyCreatedBackup(ctx, cfg, persisted, password, files, tempDir)
	if err != nil || persistedArchive.Manifest.Checksum != manifest.Checksum {
		_ = os.Remove(path)
		if err != nil {
			return fmt.Errorf("persisted scheduled full backup verification failed: %w", err)
		}
		return errors.New("persisted scheduled full backup manifest mismatch")
	}
	if err := recordBackupAudit(ctx, cfg, dataDir, "backup.created", name, map[string]string{
		"filename": name, "size": strconv.Itoa(len(archive)), "encrypted": fmt.Sprint(password != ""), "verified": "true",
	}); err != nil {
		log.Printf("WARN: scheduled backup audit event failed for %s: %v", name, err)
	}
	if err := syncDirectory(backupDir); err != nil {
		return err
	}
	return cleanupScheduledBackups(ctx, cfg, dataDir, backupDir, password)
}

func cleanupScheduledBackups(ctx context.Context, cfg *config.Config, dataDir, directory, password string) error {
	if unreadableBackupPassword(password) {
		return errors.New("backup.password_unreadable")
	}
	entries, err := os.ReadDir(directory)
	if err != nil {
		return err
	}
	retention := nestedConfigValue(cfg.Values, "server", "backup", "retention")
	retentionValues, _ := retention.(map[string]any)
	maxBackups := configInt(retentionValues["max_backups"])
	if maxBackups < 1 {
		log.Printf("WARN: max_backups: invalid, using default 1")
		maxBackups = 1
	}
	keepWeekly := maxInt(configInt(retentionValues["keep_weekly"]), 0)
	keepMonthly := maxInt(configInt(retentionValues["keep_monthly"]), 0)
	keepYearly := maxInt(configInt(retentionValues["keep_yearly"]), 0)
	type candidate struct {
		name string
		date time.Time
		kind string
	}
	var candidates []candidate
	protected := make(map[string]bool)
	for _, name := range []string{"timezones-daily.tar.gz", "timezones-daily.tar.gz.enc", "timezones-hourly.tar.gz", "timezones-hourly.tar.gz.enc"} {
		data, readErr := os.ReadFile(filepath.Join(directory, name))
		if readErr != nil {
			continue
		}
		archive, openErr := backup.Open(ctx, data, password, backup.Limits{})
		if openErr == nil && archive.Manifest.BaseBackup != "" {
			protected[archive.Manifest.BaseBackup] = true
			continue
		}
		if _, baseName, headerErr := backup.InspectHeader(data); headerErr == nil && baseName != "" {
			protected[baseName] = true
		}
	}
	for _, entry := range entries {
		if entry.IsDir() || !isProjectFullBackupName(entry.Name()) {
			continue
		}
		name := entry.Name()
		dateText := strings.TrimSuffix(strings.TrimSuffix(strings.TrimPrefix(name, "timezones_backup_"), ".tar.gz.enc"), ".tar.gz")
		date, parseErr := time.Parse("2006-01-02", dateText)
		if parseErr != nil {
			date, parseErr = time.Parse("2006-01-02_150405", dateText)
		}
		if parseErr != nil {
			info, statErr := entry.Info()
			if statErr != nil {
				continue
			}
			date = info.ModTime().UTC()
		}
		kind := fullBackupRetentionKind(date, strings.Contains(dateText, "_"))
		candidates = append(candidates, candidate{name: name, date: date, kind: kind})
	}
	sort.Slice(candidates, func(i, j int) bool { return candidates[i].date.After(candidates[j].date) })
	counts := map[string]int{"yearly": keepYearly, "monthly": keepMonthly, "weekly": keepWeekly, "daily": maxBackups}
	kept := make(map[string]bool)
	for _, item := range candidates {
		if protected[item.name] || counts[item.kind] > 0 {
			kept[item.name] = true
			if !protected[item.name] {
				counts[item.kind]--
			}
		}
	}
	for _, item := range candidates {
		if kept[item.name] {
			continue
		}
		if err := removeBackupWithAudit(ctx, cfg, dataDir, directory, item.name, "retention"); err != nil {
			log.Printf("WARN: backup.retention_cleanup could not delete %s: %v", filepath.Join(directory, item.name), err)
			continue
		}
	}
	if limit, enabled, sizeErr := backupSizeCap(retentionValues["max_total_size"], directory); sizeErr != nil {
		log.Printf("WARN: backup max_total_size is invalid: %v", sizeErr)
	} else if enabled {
		remaining, readErr := os.ReadDir(directory)
		if readErr != nil {
			return readErr
		}
		type sizedBackup struct {
			name string
			date time.Time
			size int64
		}
		var all []sizedBackup
		var total int64
		for _, entry := range remaining {
			if entry.IsDir() || !isProjectBackupName(entry.Name()) {
				continue
			}
			info, statErr := entry.Info()
			if statErr != nil {
				continue
			}
			all = append(all, sizedBackup{name: entry.Name(), date: info.ModTime(), size: info.Size()})
			total += info.Size()
		}
		sort.Slice(all, func(i, j int) bool { return all[i].date.Before(all[j].date) })
		for _, item := range all {
			if total <= limit {
				break
			}
			if protected[item.name] {
				continue
			}
			if err := removeBackupWithAudit(ctx, cfg, dataDir, directory, item.name, "size_cap"); err != nil {
				log.Printf("WARN: backup size-cap cleanup could not delete %s: %v", item.name, err)
				continue
			}
			total -= item.size
		}
		if total > limit {
			log.Printf("WARN: backup.cap_exceeded_protected_base total=%d cap=%d", total, limit)
		}
	}
	return syncDirectory(directory)
}

func fullBackupRetentionKind(date time.Time, timestampedManual bool) string {
	if timestampedManual {
		return "daily"
	}
	switch {
	case date.Month() == time.January && date.Day() == 1:
		return "yearly"
	case date.Day() == 1:
		return "monthly"
	case date.Weekday() == time.Sunday:
		return "weekly"
	default:
		return "daily"
	}
}

func unreadableBackupPassword(password string) bool {
	return strings.HasPrefix(password, "enc:v1:")
}

func backupSizeCap(value any, directory string) (int64, bool, error) {
	text := strings.TrimSpace(fmt.Sprint(value))
	if value == nil || text == "" || strings.EqualFold(text, "false") || strings.EqualFold(text, "off") || text == "0" {
		return 0, false, nil
	}
	if strings.HasSuffix(text, "%") {
		percent, err := strconv.Atoi(strings.TrimSuffix(text, "%"))
		if err != nil || percent < 1 || percent > 100 {
			return 0, false, errors.New("percentage must be between 1% and 100%")
		}
		capacity, err := backupVolumeCapacity(directory)
		if err != nil {
			return 0, false, err
		}
		capBytes := (capacity/100)*uint64(percent) + (capacity%100)*uint64(percent)/100
		if capBytes > uint64(^uint64(0)>>1) {
			return int64(^uint64(0) >> 1), true, nil
		}
		return int64(capBytes), true, nil
	}
	capBytes, err := parseConfiguredByteLimit(text)
	if err != nil || capBytes < 0 {
		return 0, false, fmt.Errorf("invalid size %q", text)
	}
	return capBytes, true, nil
}

func isProjectBackupName(name string) bool {
	return isProjectFullBackupName(name) || strings.HasPrefix(name, "timezones-") && (strings.HasSuffix(name, ".tar.gz") || strings.HasSuffix(name, ".tar.gz.enc"))
}

func isProjectFullBackupName(name string) bool {
	return (strings.HasPrefix(name, "timezones_backup_") || strings.HasPrefix(name, "timezones-")) && (strings.HasSuffix(name, ".tar.gz") || strings.HasSuffix(name, ".tar.gz.enc")) && name != "timezones-daily.tar.gz" && name != "timezones-daily.tar.gz.enc" && name != "timezones-hourly.tar.gz" && name != "timezones-hourly.tar.gz.enc"
}

func removeBackupWithAudit(ctx context.Context, cfg *config.Config, dataDir, directory, name, reason string) error {
	if err := os.Remove(filepath.Join(directory, name)); err != nil {
		return err
	}
	if err := recordBackupAudit(ctx, cfg, dataDir, "backup.deleted", name, map[string]string{"filename": name, "reason": reason}); err != nil {
		log.Printf("WARN: backup deletion audit failed for %s: %v", name, err)
	}
	if err := recordBackupAudit(ctx, cfg, dataDir, "backup.retention_cleanup", name, map[string]string{"deleted": name, "reason": reason}); err != nil {
		log.Printf("WARN: backup retention audit failed for %s: %v", name, err)
	}
	return nil
}

func maxInt(value, minimum int) int {
	if value < minimum {
		return minimum
	}
	return value
}

func latestFullBackup(ctx context.Context, directory, password string) (*scheduledFullBackup, error) {
	entries, err := os.ReadDir(directory)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	type candidate struct {
		name     string
		archive  []byte
		manifest backup.Manifest
		snapshot time.Time
	}
	var latest *candidate
	for _, entry := range entries {
		if entry.IsDir() || !isProjectFullBackupName(entry.Name()) {
			continue
		}
		path := filepath.Join(directory, entry.Name())
		data, readErr := os.ReadFile(path)
		if readErr != nil {
			return nil, fmt.Errorf("read full backup %s: %w", entry.Name(), readErr)
		}
		archive, openErr := backup.Open(ctx, data, password, backup.Limits{})
		if openErr != nil {
			if bytes.HasPrefix(data, []byte("BKUP1")) {
				if _, _, headerErr := backup.InspectHeader(data); headerErr != nil {
					return nil, fmt.Errorf("full backup %s header is corrupt: %w", entry.Name(), headerErr)
				}
				matches, matchErr := backup.PasswordMatches(data, password)
				if matchErr != nil || !matches {
					log.Printf("INFO: backup password changed or removed; daily incremental skipped")
					return nil, nil
				}
			}
			return nil, fmt.Errorf("full backup %s is corrupt or unreadable: %w", entry.Name(), openErr)
		}
		if archive.Manifest.Type != "full" {
			continue
		}
		snapshot, parseErr := time.Parse(time.RFC3339, archive.Manifest.SnapshotAt)
		if parseErr != nil {
			return nil, fmt.Errorf("full backup %s has an invalid snapshot timestamp", entry.Name())
		}
		if latest == nil || snapshot.After(latest.snapshot) {
			latest = &candidate{name: entry.Name(), archive: data, manifest: archive.Manifest, snapshot: snapshot}
		}
	}
	if latest == nil {
		return nil, nil
	}
	return &scheduledFullBackup{path: filepath.Join(directory, latest.name), data: latest.archive, manifest: latest.manifest}, nil
}

func writeScheduledIncremental(ctx context.Context, cfg *config.Config, dataDir, backupDir, name string, files []backup.File, snapshot time.Time, password string, base *scheduledFullBackup, tempDir string) error {
	archiveData, manifest, err := backup.Create(ctx, backup.CreateOptions{
		Files: files, AppVersion: Version, CreatedBy: "scheduler", CreatedAt: snapshot, SnapshotAt: snapshot,
		Password: password, BaseArchive: base.data, BaseName: filepath.Base(base.path),
	})
	if err != nil {
		return fmt.Errorf("create scheduled incremental backup: %w", err)
	}
	opened, err := backup.Open(ctx, archiveData, password, backup.Limits{})
	if err != nil {
		return fmt.Errorf("verify scheduled incremental archive: %w", err)
	}
	merged, restoredManifest, err := backup.Restore(ctx, archiveData, password, filepath.Base(base.path), base.data, backup.Limits{})
	if err != nil {
		return fmt.Errorf("verify scheduled incremental base and contents: %w", err)
	}
	if opened.Manifest.Checksum != manifest.Checksum || restoredManifest.Checksum != manifest.Checksum {
		return errors.New("scheduled incremental verification failed: manifest mismatch")
	}
	databaseFile, ok := merged["server.db"]
	if ok {
		path := filepath.Join(tempDir, "incremental-server.db")
		if err := os.WriteFile(path, databaseFile.Data, 0600); err != nil {
			return err
		}
		if err := verifySQLiteFile(path); err != nil {
			return fmt.Errorf("verify incremental database: %w", err)
		}
	}
	target := filepath.Join(backupDir, name)
	staged, err := stageBackupArchive(backupDir, archiveData)
	if err != nil {
		return fmt.Errorf("stage scheduled incremental backup: %w", err)
	}
	defer os.Remove(staged)
	persisted, err := readBackupFile(staged, backup.DefaultLimits().MaxArchiveSize)
	if err != nil {
		return fmt.Errorf("read scheduled incremental for verification: %w", err)
	}
	persistedFiles, persistedManifest, err := backup.Restore(ctx, persisted, password, filepath.Base(base.path), base.data, backup.Limits{})
	if err != nil || persistedManifest.Checksum != manifest.Checksum {
		if err != nil {
			return fmt.Errorf("persisted scheduled incremental verification failed: %w", err)
		}
		return errors.New("persisted scheduled incremental manifest mismatch")
	}
	if databaseFile, ok := persistedFiles["server.db"]; ok {
		path := filepath.Join(tempDir, "persisted-incremental-server.db")
		if err := os.WriteFile(path, databaseFile.Data, 0600); err != nil {
			return err
		}
		if err := verifySQLiteFile(path); err != nil {
			return fmt.Errorf("verify persisted incremental database: %w", err)
		}
	}
	if err := replaceStagedBackup(staged, target); err != nil {
		return fmt.Errorf("install scheduled incremental backup: %w", err)
	}
	if err := recordBackupAudit(ctx, cfg, dataDir, "backup.daily_updated", name, map[string]string{
		"filename": name, "changed_files": strconv.Itoa(len(opened.Files)), "verified": "true",
	}); err != nil {
		log.Printf("WARN: scheduled incremental audit event failed for %s: %v", name, err)
	}
	return syncDirectory(backupDir)
}

func stageBackupArchive(directory string, data []byte) (string, error) {
	file, err := os.CreateTemp(directory, ".timezones-backup-staged-*")
	if err != nil {
		return "", err
	}
	path := file.Name()
	cleanup := func(cause error) (string, error) {
		_ = file.Close()
		_ = os.Remove(path)
		return "", cause
	}
	if err := file.Chmod(0600); err != nil {
		return cleanup(err)
	}
	if _, err := file.Write(data); err != nil {
		return cleanup(err)
	}
	if err := file.Sync(); err != nil {
		return cleanup(err)
	}
	if err := file.Close(); err != nil {
		_ = os.Remove(path)
		return "", err
	}
	return path, nil
}

func replaceStagedBackup(staged, target string) error {
	previous := ""
	if _, err := os.Lstat(target); err == nil {
		file, err := os.CreateTemp(filepath.Dir(target), ".timezones-backup-previous-*")
		if err != nil {
			return err
		}
		previous = file.Name()
		if err := file.Close(); err != nil {
			_ = os.Remove(previous)
			return err
		}
		if err := os.Remove(previous); err != nil {
			return err
		}
		if err := os.Rename(target, previous); err != nil {
			return err
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	if err := os.Rename(staged, target); err != nil {
		if previous != "" {
			_ = os.Rename(previous, target)
		}
		return err
	}
	if previous != "" {
		if err := os.Remove(previous); err != nil {
			log.Printf("WARN: old incremental backup could not be removed after replacement: %v", err)
		}
	}
	return syncDirectory(filepath.Dir(target))
}

func addDatabaseSnapshot(ctx context.Context, store *database.Store, tempDir string, files []backup.File, label string) ([]backup.File, error) {
	snapshotPath := filepath.Join(tempDir, "server.db")
	if err := store.Backup(ctx, snapshotPath); err != nil {
		return nil, fmt.Errorf("snapshot %s: %w", label, err)
	}
	if err := verifySQLiteFile(snapshotPath); err != nil {
		return nil, fmt.Errorf("verify %s snapshot: %w", label, err)
	}
	content, err := os.ReadFile(snapshotPath)
	if err != nil {
		return nil, err
	}
	info, err := os.Stat(snapshotPath)
	if err != nil {
		return nil, err
	}
	for _, existing := range files {
		if existing.Path == "server.db" {
			return nil, errors.New("backup content contains duplicate server.db files")
		}
	}
	return append(files, backup.File{Path: "server.db", Data: content, Mode: 0600, ModTime: info.ModTime()}), nil
}

func newBackupTempDir() (string, error) {
	base := filepath.Join(os.TempDir(), paths.OrgName)
	if err := os.MkdirAll(base, 0755); err != nil {
		return "", err
	}
	return os.MkdirTemp(base, paths.ProjectName+"-")
}

func backupDirectoryMode() os.FileMode {
	if os.Geteuid() == 0 {
		return 0755
	}
	return 0700
}

func ensureWritableBackupDirectory(directory string) error {
	if err := os.MkdirAll(directory, backupDirectoryMode()); err != nil {
		return backupDirectoryError(directory, err)
	}
	return nil
}

func backupDirectoryError(directory string, cause error) error {
	owner := "unknown"
	mode := "unknown"
	if info, err := os.Stat(directory); err == nil {
		mode = info.Mode().Perm().String()
		owner = fmt.Sprintf("%v", info.Sys())
	}
	user, err := user.Current()
	if err == nil && user.Username != "" {
		return fmt.Errorf("backup directory %s is unavailable (owner=%s mode=%s user=%s): %w", directory, owner, mode, user.Username, cause)
	}
	return fmt.Errorf("backup directory %s is unavailable (owner=%s mode=%s): %w", directory, owner, mode, cause)
}

func backupWriteProbe(directory string) error {
	file, err := os.CreateTemp(directory, ".timezones-backup-probe-*")
	if err != nil {
		return err
	}
	name := file.Name()
	if err := file.Chmod(0600); err != nil {
		_ = file.Close()
		_ = os.Remove(name)
		return err
	}
	if err := file.Sync(); err != nil {
		_ = file.Close()
		_ = os.Remove(name)
		return err
	}
	if err := file.Close(); err != nil {
		_ = os.Remove(name)
		return err
	}
	return os.Remove(name)
}

func resolveBackupOutput(directory, filename string, created time.Time, encrypted bool) (string, error) {
	extension := ".tar.gz"
	if encrypted {
		extension += ".enc"
	}
	if filename == "" {
		filename = "timezones_backup_" + created.UTC().Format("2006-01-02_150405") + extension
	} else if !strings.HasSuffix(filename, ".tar.gz") && !strings.HasSuffix(filename, ".tar.gz.enc") {
		filename += extension
	} else if encrypted && !strings.HasSuffix(filename, ".tar.gz.enc") || !encrypted && strings.HasSuffix(filename, ".tar.gz.enc") {
		return "", errors.New("backup filename extension does not match encryption state")
	}
	path := filename
	if !filepath.IsAbs(path) {
		path = filepath.Join(directory, path)
	}
	absolute, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	if strings.Contains(filename, "..") {
		return "", errors.New("backup filename must not contain parent-directory traversal")
	}
	if err := os.MkdirAll(filepath.Dir(absolute), backupDirectoryMode()); err != nil {
		return "", err
	}
	return absolute, nil
}

func writeBackupExclusive(path string, data []byte) error {
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	defer file.Close()
	if err := file.Chmod(0600); err != nil {
		_ = os.Remove(path)
		return err
	}
	if _, err := file.Write(data); err != nil {
		_ = os.Remove(path)
		return err
	}
	if err := file.Sync(); err != nil {
		_ = os.Remove(path)
		return err
	}
	if err := file.Close(); err != nil {
		_ = os.Remove(path)
		return err
	}
	return nil
}

func verifyCreatedBackup(ctx context.Context, cfg *config.Config, archiveData []byte, password string, files []backup.File, tempDir string) (backup.Archive, error) {
	opened, err := backup.Open(ctx, archiveData, password, backup.Limits{})
	if err != nil {
		return backup.Archive{}, err
	}
	if opened.Manifest.Type != "full" {
		return backup.Archive{}, errors.New("created backup is not a full archive")
	}
	if len(opened.Files) != len(files) {
		return backup.Archive{}, errors.New("archive content count differs from source")
	}
	staging, err := os.MkdirTemp(tempDir, "verify-")
	if err != nil {
		return backup.Archive{}, err
	}
	defer os.RemoveAll(staging)
	for _, file := range files {
		extracted, ok := opened.Files[file.Path]
		if !ok || !bytes.Equal(extracted.Data, file.Data) {
			return backup.Archive{}, fmt.Errorf("archive content mismatch for %s", file.Path)
		}
		destination, err := secureStagingPath(staging, file.Path)
		if err != nil {
			return backup.Archive{}, err
		}
		if err := os.MkdirAll(filepath.Dir(destination), 0700); err != nil {
			return backup.Archive{}, err
		}
		if err := os.WriteFile(destination, extracted.Data, os.FileMode(extracted.Mode)&0777); err != nil {
			return backup.Archive{}, err
		}
	}
	if snapshot, ok := opened.Files["server.db"]; ok {
		databasePath := filepath.Join(staging, "server.db")
		if err := os.WriteFile(databasePath, snapshot.Data, 0600); err != nil {
			return backup.Archive{}, err
		}
		if err := verifySQLiteFile(databasePath); err != nil {
			return backup.Archive{}, err
		}
	}
	if err := verifyBackupPGPKeypair(ctx, opened.Files, staging, cfg); err != nil {
		return backup.Archive{}, err
	}
	return opened, nil
}

func secureStagingPath(root, name string) (string, error) {
	clean := filepath.Clean(filepath.FromSlash(name))
	if clean == "." || filepath.IsAbs(clean) || clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("unsafe restore path %q", name)
	}
	rootAbs, err := filepath.Abs(root)
	if err != nil {
		return "", err
	}
	path, err := filepath.Abs(filepath.Join(rootAbs, clean))
	if err != nil {
		return "", err
	}
	relative, err := filepath.Rel(rootAbs, path)
	if err != nil || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("restore path escaped staging directory: %q", name)
	}
	return path, nil
}

func verifySQLiteFile(path string) error {
	abs, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	dsn := (&url.URL{Scheme: "file", Path: abs}).String() + "?mode=ro"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return err
	}
	defer db.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	var result string
	if err := db.QueryRowContext(ctx, "PRAGMA integrity_check").Scan(&result); err != nil {
		return err
	}
	if result != "ok" {
		return fmt.Errorf("SQLite integrity check failed: %s", result)
	}
	return nil
}

func restoreManualBackup(ctx context.Context, command string, cfg *config.Config, configDir, dataDir, backupDir, inputPath string, legacySecrets map[string]string, secretEvents []string) error {
	if inputPath == "" || strings.HasPrefix(inputPath, "-") {
		return errors.New("restore requires one backup file path")
	}
	limits, err := restoreLimits(cfg.Values)
	if err != nil {
		return err
	}
	archiveBytes, err := readBackupFile(inputPath, limits.MaxArchiveSize)
	if err != nil {
		if errors.Is(err, backup.ErrLimitExceeded) {
			return fmt.Errorf("%w: %v", backup.ErrRestoreLimit, err)
		}
		return err
	}
	password := ""
	if bytes.HasPrefix(archiveBytes, []byte("BKUP1")) {
		password, err = promptBackupPassword()
		if err != nil {
			return err
		}
	}
	if command == "test" {
		opened, err := openManualBackup(ctx, archiveBytes, password, inputPath, limits)
		if err != nil {
			return fmt.Errorf("backup verification failed: %w", err)
		}
		directory, err := newBackupTempDir()
		if err != nil {
			return err
		}
		defer os.RemoveAll(directory)
		if err := stageRestoreFiles(opened.Files, filepath.Join(directory, "extract")); err != nil {
			return err
		}
		if err := validateRestoredDatabase(opened.Files, directory); err != nil {
			return err
		}
		if err := verifyBackupPGPKeypair(ctx, opened.Files, filepath.Join(directory, "extract"), cfg); err != nil {
			return err
		}
		fmt.Println("Backup verification passed")
		return nil
	}
	opened, err := openManualBackup(ctx, archiveBytes, password, inputPath, limits)
	if err != nil {
		return fmt.Errorf("verify backup: %w", err)
	}
	if _, ok := opened.Files["server.yml"]; !ok {
		return errors.New("backup does not contain server.yml")
	}
	tempDir, err := newBackupTempDir()
	if err != nil {
		return fmt.Errorf("create private restore workspace: %w", err)
	}
	defer os.RemoveAll(tempDir)
	if err := stageRestoreFiles(opened.Files, filepath.Join(tempDir, "extract")); err != nil {
		return fmt.Errorf("stage backup contents: %w", err)
	}
	if err := validateRestoredDatabase(opened.Files, tempDir); err != nil {
		return err
	}
	if err := verifyBackupPGPKeypair(ctx, opened.Files, filepath.Join(tempDir, "extract"), cfg); err != nil {
		return err
	}
	currentToken := nestedConfigString(cfg.Values, "server", "token")
	files, err := preserveRestoreOperatorToken(opened.Files, currentToken)
	if err != nil {
		return err
	}
	if err := rewriteExternalTLSPaths(files, configDir); err != nil {
		return err
	}
	store, err := openDatabase(cfg, dataDir, legacySecrets)
	if err != nil {
		return fmt.Errorf("open current database for restore authorization: %w", err)
	}
	empty, err := databaseIsEmpty(ctx, store, nestedConfigString(cfg.Values, "server", "database", "driver"))
	if err != nil {
		_ = store.Close()
		return fmt.Errorf("check whether the database is empty: %w", err)
	}
	for _, event := range secretEvents {
		parts := strings.SplitN(event, "\x00", 2)
		if len(parts) == 2 {
			if err := writeSecretAuditEvent(store, cfg, parts[0], parts[1]); err != nil {
				_ = store.Close()
				return err
			}
		}
	}
	if err := authorizeRestore(empty, cfg); err != nil {
		_ = store.Close()
		return err
	}
	if err := store.Close(); err != nil {
		return fmt.Errorf("close database before restore: %w", err)
	}
	targets, remoteDatabase, err := restoreTargets(files, opened.Manifest, cfg, configDir, dataDir, empty)
	if err != nil {
		return err
	}
	postApply := []func() error{}
	if remoteDatabase != nil {
		postApply = append(postApply, func() error { return seedRemoteDatabase(ctx, cfg, dataDir, *remoteDatabase) })
	}
	if err := applyRestoreTargets(ctx, targets, opened.Manifest.Deleted, configDir, dataDir, cfg, postApply...); err != nil {
		return fmt.Errorf("apply restore: %w", err)
	}
	fingerprint := sha256.Sum256(archiveBytes)
	if err := recordBackupAudit(ctx, cfg, dataDir, "backup.restored", filepath.Base(inputPath), map[string]string{
		"filename": filepath.Base(inputPath), "sha256": hex.EncodeToString(fingerprint[:]),
	}); err != nil {
		log.Printf("WARN: restore audit event failed for %s: %v", filepath.Base(inputPath), err)
	}
	fmt.Printf("Backup restored: %s\nRestart the server to apply restored configuration.\n", inputPath)
	return nil
}

func stageRestoreFiles(files map[string]backup.File, root string) error {
	if err := os.Mkdir(root, 0700); err != nil {
		return err
	}
	for name, file := range files {
		destination, err := secureStagingPath(root, name)
		if err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(destination), 0700); err != nil {
			return err
		}
		mode := os.FileMode(file.Mode) & 0777
		if mode == 0 || mode&06000 != 0 {
			mode = 0600
		}
		if err := os.WriteFile(destination, file.Data, mode); err != nil {
			return err
		}
		if err := os.Chmod(destination, mode); err != nil {
			return err
		}
	}
	return nil
}

func openManualBackup(ctx context.Context, archiveBytes []byte, password, inputPath string, limits backup.Limits) (backup.Archive, error) {
	opened, err := backup.Open(ctx, archiveBytes, password, limits)
	if errors.Is(err, backup.ErrLimitExceeded) {
		return backup.Archive{}, fmt.Errorf("%w: %v", backup.ErrRestoreLimit, err)
	}
	if err != nil || opened.Manifest.Type != "incremental" {
		return opened, err
	}
	basePath := filepath.Join(filepath.Dir(inputPath), filepath.FromSlash(opened.Manifest.BaseBackup))
	baseBytes, err := readBackupFile(basePath, limits.MaxArchiveSize)
	if err != nil {
		if errors.Is(err, backup.ErrLimitExceeded) {
			return backup.Archive{}, fmt.Errorf("%w: %v", backup.ErrRestoreLimit, err)
		}
		return backup.Archive{}, fmt.Errorf("%w: %v", backup.ErrBaseMissing, err)
	}
	files, manifest, err := backup.Restore(ctx, archiveBytes, password, filepath.Base(basePath), baseBytes, limits)
	if err != nil {
		return backup.Archive{}, err
	}
	opened.Files, opened.Manifest = files, manifest
	return opened, nil
}

func readBackupFile(path string, maximum int64) ([]byte, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, fmt.Errorf("backup file not found or unreadable: %w", err)
	}
	if !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
		return nil, errors.New("backup path must be a regular file")
	}
	if info.Size() <= 0 {
		return nil, errors.New("backup archive size is outside the configured limits")
	}
	if info.Size() > maximum {
		return nil, fmt.Errorf("%w: backup archive exceeds the configured size limit", backup.ErrLimitExceeded)
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("read backup file: %w", err)
	}
	defer file.Close()
	content, err := io.ReadAll(io.LimitReader(file, maximum+1))
	if err != nil {
		return nil, err
	}
	if int64(len(content)) > maximum {
		return nil, fmt.Errorf("%w: backup archive exceeds the configured size limit", backup.ErrLimitExceeded)
	}
	return content, nil
}

func promptBackupPassword() (string, error) {
	fmt.Fprint(os.Stderr, "Enter backup password: ")
	if term.IsTerminal(int(syscall.Stdin)) {
		password, err := term.ReadPassword(int(syscall.Stdin))
		fmt.Fprintln(os.Stderr)
		if err != nil {
			return "", errors.New("unable to read backup password")
		}
		if len(password) == 0 {
			return "", errors.New("backup password is required")
		}
		return string(password), nil
	}
	line, err := bufio.NewReader(os.Stdin).ReadString('\n')
	if err != nil && len(line) == 0 {
		return "", errors.New("unable to read backup password")
	}
	password := strings.TrimRight(line, "\r\n")
	if password == "" {
		return "", errors.New("backup password is required")
	}
	return password, nil
}

func restoreLimits(values map[string]any) (backup.Limits, error) {
	limits := backup.DefaultRestoreLimits()
	settings, _ := nestedConfigValue(values, "server", "restore").(map[string]any)
	if settings == nil {
		return limits, nil
	}
	var err error
	if value := settings["max_archive_size"]; value != nil {
		limits.MaxArchiveSize, err = parseConfiguredByteLimit(value)
		if err != nil {
			return backup.Limits{}, fmt.Errorf("invalid server.restore.max_archive_size: %w", err)
		}
	}
	if value := settings["max_expanded_size"]; value != nil {
		limits.MaxExpandedSize, err = parseConfiguredByteLimit(value)
		if err != nil {
			return backup.Limits{}, fmt.Errorf("invalid server.restore.max_expanded_size: %w", err)
		}
	}
	limits.MaxFileSize = limits.MaxExpandedSize
	if value := settings["max_files"]; value != nil {
		limits.MaxFiles = configInt(value)
	}
	if value := settings["max_path_length"]; value != nil {
		limits.MaxPathLength = configInt(value)
	}
	if limits.MaxArchiveSize < 1 || limits.MaxExpandedSize < 1 || limits.MaxFiles < 1 || limits.MaxPathLength < 1 {
		return backup.Limits{}, errors.New("server.restore limits must be positive")
	}
	return limits, nil
}

func parseConfiguredByteLimit(value any) (int64, error) {
	switch typed := value.(type) {
	case int:
		return int64(typed), nil
	case int64:
		return typed, nil
	case float64:
		return int64(typed), nil
	case string:
		text := strings.TrimSpace(strings.ToUpper(typed))
		if text == "" {
			return 0, errors.New("size is empty")
		}
		multiplier := int64(1)
		for _, item := range []struct {
			suffix string
			value  int64
		}{{"KIB", 1 << 10}, {"KB", 1 << 10}, {"K", 1 << 10}, {"MIB", 1 << 20}, {"MB", 1 << 20}, {"M", 1 << 20}, {"GIB", 1 << 30}, {"GB", 1 << 30}, {"G", 1 << 30}, {"TIB", 1 << 40}, {"TB", 1 << 40}, {"T", 1 << 40}} {
			if strings.HasSuffix(text, item.suffix) {
				multiplier = item.value
				text = strings.TrimSpace(strings.TrimSuffix(text, item.suffix))
				break
			}
		}
		number, err := strconv.ParseInt(text, 10, 64)
		if err != nil || number < 0 {
			return 0, errors.New("size must be a non-negative integer with an optional K/M/G/T suffix")
		}
		if number > int64(^uint64(0)>>1)/multiplier {
			return 0, errors.New("size is too large")
		}
		return number * multiplier, nil
	default:
		return 0, fmt.Errorf("unsupported size value %T", value)
	}
}

func validateRestoredDatabase(files map[string]backup.File, tempDir string) error {
	file, exists := files["server.db"]
	if !exists {
		return nil
	}
	path := filepath.Join(tempDir, "restore-check.db")
	if err := os.WriteFile(path, file.Data, 0600); err != nil {
		return err
	}
	if err := verifySQLiteFile(path); err != nil {
		return fmt.Errorf("restored database integrity check failed: %w", err)
	}
	return nil
}

func verifyBackupPGPKeypair(ctx context.Context, files map[string]backup.File, extractedDir string, cfg *config.Config) error {
	_, hasPublic := files["security/pgp.pub.asc"]
	_, hasPrivate := files["security/pgp.priv.asc.enc"]
	if !hasPublic && !hasPrivate {
		return nil
	}
	if !hasPublic || !hasPrivate {
		return errors.New("backup contains an incomplete security PGP keypair")
	}
	databasePath := filepath.Join(extractedDir, "server.db")
	if _, err := os.Stat(databasePath); err != nil {
		return errors.New("backup contains a security PGP keypair without its installation secret database")
	}
	store, err := database.Open(ctx, database.Options{Driver: "sqlite", Path: databasePath})
	if err != nil {
		return fmt.Errorf("open backup database for PGP verification: %w", err)
	}
	defer func() {
		if err := store.Close(); err != nil {
			log.Printf("WARN: backup verification database close failed: %v", err)
		}
	}()
	app := server.New(nil, cfg, "127.0.0.1", "", Version, BuildDate, CommitID)
	app.SetDatabase(store)
	app.SetConfigDir(extractedDir)
	fingerprint, _, _, err := app.SecurityPGPKeyInfo()
	if err != nil {
		return fmt.Errorf("verify backup security PGP keypair: %w", err)
	}
	metadata, err := store.GetSecurityPGPMetadata(ctx)
	if err != nil {
		return fmt.Errorf("verify backup PGP metadata: %w", err)
	}
	if !strings.EqualFold(metadata.Fingerprint, fingerprint) {
		return errors.New("backup security PGP fingerprint does not match its database metadata")
	}
	return nil
}

func preserveRestoreOperatorToken(files map[string]backup.File, token string) (map[string]backup.File, error) {
	cloned := make(map[string]backup.File, len(files)+1)
	for name, file := range files {
		if strings.HasSuffix(name, ".yml") || strings.HasSuffix(name, ".yaml") {
			content, err := removeServerToken(file.Data)
			if err != nil {
				return nil, fmt.Errorf("sanitize restored config %s: %w", name, err)
			}
			file.Data = content
		}
		cloned[name] = file
	}
	secrets, exists := cloned["secrets.yml"]
	secretValues := map[string]any{}
	if exists {
		if err := yaml.Unmarshal(secrets.Data, &secretValues); err != nil {
			return nil, fmt.Errorf("parse restored secrets.yml: %w", err)
		}
	}
	server, _ := secretValues["server"].(map[string]any)
	if server == nil {
		server = map[string]any{}
		secretValues["server"] = server
	}
	server["token"] = token
	content, err := yaml.Marshal(secretValues)
	if err != nil {
		return nil, err
	}
	if !exists {
		cloned["secrets.yml"] = backup.File{Path: "secrets.yml", Mode: 0600, ModTime: time.Now().UTC()}
	}
	secrets = cloned["secrets.yml"]
	secrets.Data = content
	secrets.Mode = 0600
	cloned["secrets.yml"] = secrets
	return cloned, nil
}

func removeServerToken(data []byte) ([]byte, error) {
	var values map[string]any
	if err := yaml.Unmarshal(data, &values); err != nil {
		return nil, err
	}
	deleteNestedServerToken(values)
	return yaml.Marshal(values)
}

func deleteNestedServerToken(values map[string]any) {
	if server, ok := values["server"].(map[string]any); ok {
		delete(server, "token")
	}
}

func rewriteExternalTLSPaths(files map[string]backup.File, configDir string) error {
	pathsByRole := map[string]string{}
	for name := range files {
		parts := strings.Split(filepath.ToSlash(name), "/")
		if len(parts) == 3 && parts[0] == "ssl-external" && (parts[1] == "cert" || parts[1] == "key") {
			pathsByRole[parts[1]] = filepath.Join(configDir, "ssl", parts[2])
		}
	}
	if len(pathsByRole) == 0 {
		return nil
	}
	for name, file := range files {
		if name != "server.yml" && !strings.HasPrefix(name, "server.d/") {
			continue
		}
		var values map[string]any
		if err := yaml.Unmarshal(file.Data, &values); err != nil {
			return fmt.Errorf("parse %s for TLS path rewrite: %w", name, err)
		}
		server, _ := values["server"].(map[string]any)
		if server == nil {
			continue
		}
		ssl, _ := server["ssl"].(map[string]any)
		if ssl == nil {
			continue
		}
		changed := false
		for role, target := range pathsByRole {
			if _, exists := ssl[role]; exists {
				ssl[role] = target
				changed = true
			}
		}
		if changed {
			content, err := yaml.Marshal(values)
			if err != nil {
				return err
			}
			file.Data = content
			files[name] = file
		}
	}
	return nil
}

func databaseIsEmpty(ctx context.Context, store *database.Store, driver string) (bool, error) {
	count := int64(0)
	tables := []string{"owners", "api_tokens", "security_reports", "security_thanks", "security_pgp_metadata", "security_operation_limits", "captcha_challenges", "scheduler_tasks", "scheduler_history", "backups", "ip_blocks", "rate_limits", "audit_log", "request_metrics_hourly"}
	if driver == "" {
		driver = "sqlite"
	}
	err := store.ReadWithTimeout(ctx, 15*time.Second, func(ctx context.Context, db *sql.DB) error {
		for _, table := range tables {
			var rowCount int64
			query := "SELECT COUNT(*) FROM " + database.TableName(driver, table)
			if err := db.QueryRowContext(ctx, query).Scan(&rowCount); err != nil {
				return err
			}
			count += rowCount
		}
		return nil
	})
	return count == 0, err
}

func authorizeRestore(empty bool, cfg *config.Config) error {
	if empty {
		return nil
	}
	if os.Geteuid() == 0 {
		return requireTypedConfirmation("Restore will overwrite server configuration and data. Type RESTORE to continue:", "RESTORE")
	}
	return authorizeMaintenanceOperator(cfg)
}

func restoreTargets(files map[string]backup.File, manifest backup.Manifest, cfg *config.Config, configDir, dataDir string, databaseEmpty bool) (map[string]backup.File, *backup.File, error) {
	targets := make(map[string]backup.File, len(files))
	var remoteDatabase *backup.File
	mainDatabase, remote, err := configuredDatabaseFile(cfg, dataDir)
	if err != nil {
		return nil, nil, err
	}
	for name, file := range files {
		var target string
		switch {
		case name == "server.yml" || name == "secrets.yml" || strings.HasPrefix(name, "server.d/") || strings.HasPrefix(name, "assets/") || strings.HasPrefix(name, "template/") || strings.HasPrefix(name, "ssl/") || strings.HasPrefix(name, "security/"):
			target = filepath.Join(configDir, filepath.FromSlash(name))
		case strings.HasPrefix(name, "ssl-external/"):
			parts := strings.Split(filepath.ToSlash(name), "/")
			if len(parts) != 3 || (parts[1] != "cert" && parts[1] != "key") {
				return nil, nil, fmt.Errorf("invalid external TLS archive path %q", name)
			}
			target = filepath.Join(configDir, "ssl", parts[2])
			if parts[1] == "key" {
				file.Mode = 0600
			}
		case name == "server.db":
			if remote {
				if databaseEmpty {
					fileCopy := file
					remoteDatabase = &fileCopy
				}
				continue
			}
			target = mainDatabase
		case strings.HasPrefix(name, "data/"):
			target = filepath.Join(dataDir, filepath.FromSlash(strings.TrimPrefix(name, "data/")))
		default:
			return nil, nil, fmt.Errorf("unsupported path in backup: %s", name)
		}
		if name == "secrets.yml" || name == "server.yml" || strings.HasPrefix(name, "server.d/") || name == "security/pgp.priv.asc.enc" {
			file.Mode = 0600
		}
		if target == "" {
			return nil, nil, fmt.Errorf("restore path is empty for %s", name)
		}
		if _, exists := targets[target]; exists {
			return nil, nil, fmt.Errorf("backup maps multiple files to %s", target)
		}
		targets[target] = file
	}
	_ = manifest
	return targets, remoteDatabase, nil
}

func seedRemoteDatabase(ctx context.Context, cfg *config.Config, dataDir string, file backup.File) error {
	tempDir, err := newBackupTempDir()
	if err != nil {
		return fmt.Errorf("create remote database seed workspace: %w", err)
	}
	defer os.RemoveAll(tempDir)
	snapshotPath := filepath.Join(tempDir, "server.db")
	if err := os.WriteFile(snapshotPath, file.Data, 0600); err != nil {
		return err
	}
	if err := verifySQLiteFile(snapshotPath); err != nil {
		return fmt.Errorf("verify remote database seed: %w", err)
	}
	abs, err := filepath.Abs(snapshotPath)
	if err != nil {
		return err
	}
	source, err := sql.Open("sqlite", (&url.URL{Scheme: "file", Path: abs}).String()+"?mode=ro")
	if err != nil {
		return err
	}
	defer source.Close()
	rows, err := source.QueryContext(ctx, "SELECT name FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite_%' ORDER BY name")
	if err != nil {
		return fmt.Errorf("list tables in remote database seed: %w", err)
	}
	tables := []string{}
	for rows.Next() {
		var table string
		if err := rows.Scan(&table); err != nil {
			_ = rows.Close()
			return err
		}
		if !validSQLIdentifier(table) {
			_ = rows.Close()
			return fmt.Errorf("unsupported table name in database backup: %q", table)
		}
		tables = append(tables, table)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	sort.SliceStable(tables, func(i, j int) bool {
		if tables[i] == "owners" {
			return true
		}
		if tables[j] == "owners" {
			return false
		}
		if tables[i] == "api_tokens" {
			return false
		}
		if tables[j] == "api_tokens" {
			return true
		}
		return tables[i] < tables[j]
	})
	store, err := openDatabase(cfg, dataDir, nil)
	if err != nil {
		return fmt.Errorf("open remote database for restore: %w", err)
	}
	defer func() {
		if err := store.Close(); err != nil {
			log.Printf("WARN: remote database close after restore failed: %v", err)
		}
	}()
	driver := nestedConfigString(cfg.Values, "server", "database", "driver")
	return store.WriteWithTimeout(ctx, backupOperationTimeout, func(tx *sql.Tx) error {
		for _, table := range tables {
			columnRows, err := source.QueryContext(ctx, "PRAGMA table_info("+quoteSQLIdentifier(table)+")")
			if err != nil {
				return fmt.Errorf("read columns for backup table %s: %w", table, err)
			}
			columns := []string{}
			for columnRows.Next() {
				var ordinal, notNull, primaryKey int
				var name, kind string
				var defaultValue any
				if err := columnRows.Scan(&ordinal, &name, &kind, &notNull, &defaultValue, &primaryKey); err != nil {
					_ = columnRows.Close()
					return err
				}
				if !validSQLIdentifier(name) {
					_ = columnRows.Close()
					return fmt.Errorf("unsupported column name in database backup: %q", name)
				}
				columns = append(columns, name)
			}
			if err := columnRows.Err(); err != nil {
				_ = columnRows.Close()
				return err
			}
			if err := columnRows.Close(); err != nil {
				return err
			}
			if len(columns) == 0 {
				continue
			}
			columnNames := make([]string, len(columns))
			placeholders := make([]string, len(columns))
			for index, name := range columns {
				columnNames[index] = quoteSQLIdentifier(name)
				placeholders[index] = "?"
			}
			query := "SELECT " + strings.Join(columnNames, ",") + " FROM " + quoteSQLIdentifier(table)
			insert := "INSERT OR REPLACE INTO " + quoteSQLIdentifier(database.TableName(driver, table)) + " (" + strings.Join(columnNames, ",") + ") VALUES (" + strings.Join(placeholders, ",") + ")"
			dataRows, err := source.QueryContext(ctx, query)
			if err != nil {
				return fmt.Errorf("read backup table %s: %w", table, err)
			}
			for dataRows.Next() {
				values := make([]any, len(columns))
				destinations := make([]any, len(columns))
				for index := range values {
					destinations[index] = &values[index]
				}
				if err := dataRows.Scan(destinations...); err != nil {
					_ = dataRows.Close()
					return err
				}
				if _, err := tx.ExecContext(ctx, insert, values...); err != nil {
					_ = dataRows.Close()
					return fmt.Errorf("restore backup table %s: %w", table, err)
				}
			}
			if err := dataRows.Err(); err != nil {
				_ = dataRows.Close()
				return err
			}
			if err := dataRows.Close(); err != nil {
				return err
			}
		}
		return nil
	})
}

func validSQLIdentifier(value string) bool {
	if value == "" {
		return false
	}
	for index, char := range value {
		if !(char == '_' || char >= 'a' && char <= 'z' || char >= 'A' && char <= 'Z' || index > 0 && char >= '0' && char <= '9') {
			return false
		}
	}
	return true
}

func quoteSQLIdentifier(value string) string {
	return `"` + strings.ReplaceAll(value, `"`, `""`) + `"`
}

func applyRestoreTargets(ctx context.Context, targets map[string]backup.File, deleted []string, configDir, dataDir string, cfg *config.Config, postApply ...func() error) error {
	_ = cfg
	rootForTarget := func(target string) (string, error) {
		for _, root := range []string{configDir, dataDir} {
			rootAbs, err := filepath.Abs(root)
			if err != nil {
				return "", err
			}
			targetAbs, err := filepath.Abs(target)
			if err != nil {
				return "", err
			}
			rel, err := filepath.Rel(rootAbs, targetAbs)
			if err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel) {
				return rootAbs, nil
			}
		}
		return "", fmt.Errorf("restore target is outside config and data directories: %s", target)
	}
	type stagedChange struct {
		target string
		temp   string
		backup string
		hadOld bool
	}
	changes := make([]stagedChange, 0, len(targets)+len(deleted))
	seenTargets := make(map[string]struct{}, len(targets)+len(deleted))
	cleanupStages := func() {
		for _, change := range changes {
			if change.temp != "" {
				_ = os.Remove(change.temp)
			}
		}
	}
	stage := func(target string, file backup.File, remove bool) error {
		if _, exists := seenTargets[target]; exists {
			return fmt.Errorf("restore target is listed more than once: %s", target)
		}
		seenTargets[target] = struct{}{}
		root, err := rootForTarget(target)
		if err != nil {
			return err
		}
		if err := ensureNoSymlinkParents(root, filepath.Dir(target)); err != nil {
			return err
		}
		change := stagedChange{target: target}
		if info, err := os.Lstat(target); err == nil {
			if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
				return fmt.Errorf("restore target is not a regular file: %s", target)
			}
			change.hadOld = true
		} else if !os.IsNotExist(err) {
			return err
		}
		if !remove {
			tempFile, err := os.CreateTemp(filepath.Dir(target), ".timezones-restore-stage-*")
			if err != nil {
				return err
			}
			change.temp = tempFile.Name()
			mode := os.FileMode(file.Mode) & 0777
			if mode == 0 || mode&06000 != 0 {
				mode = 0600
			}
			if err := tempFile.Chmod(mode); err != nil {
				_ = tempFile.Close()
				_ = os.Remove(change.temp)
				return err
			}
			if _, err := tempFile.Write(file.Data); err != nil {
				_ = tempFile.Close()
				_ = os.Remove(change.temp)
				return err
			}
			if err := tempFile.Sync(); err != nil {
				_ = tempFile.Close()
				_ = os.Remove(change.temp)
				return err
			}
			if err := tempFile.Close(); err != nil {
				_ = os.Remove(change.temp)
				return err
			}
		}
		changes = append(changes, change)
		return nil
	}
	for target, file := range targets {
		if err := ctx.Err(); err != nil {
			cleanupStages()
			return err
		}
		if err := stage(target, file, false); err != nil {
			cleanupStages()
			return err
		}
	}
	for _, name := range deleted {
		target, err := restoreDeletedTarget(name, configDir, dataDir)
		if err != nil {
			cleanupStages()
			return err
		}
		if target == "" {
			continue
		}
		if err := stage(target, backup.File{}, true); err != nil {
			cleanupStages()
			return err
		}
	}
	rollback := func(applied int) {
		for i := applied - 1; i >= 0; i-- {
			change := changes[i]
			_ = os.Remove(change.target)
			if change.hadOld && change.backup != "" {
				_ = os.Rename(change.backup, change.target)
			}
		}
	}
	for i := range changes {
		if err := ctx.Err(); err != nil {
			rollback(i)
			cleanupStages()
			return err
		}
		change := &changes[i]
		if change.hadOld {
			backupFile, err := os.CreateTemp(filepath.Dir(change.target), ".timezones-restore-previous-*")
			if err != nil {
				rollback(i)
				cleanupStages()
				return err
			}
			change.backup = backupFile.Name()
			if err := backupFile.Close(); err != nil {
				_ = os.Remove(change.backup)
				rollback(i)
				cleanupStages()
				return err
			}
			if err := os.Remove(change.backup); err != nil {
				rollback(i)
				cleanupStages()
				return err
			}
			if err := os.Rename(change.target, change.backup); err != nil {
				rollback(i)
				cleanupStages()
				return err
			}
		}
		if change.temp != "" {
			if err := os.Rename(change.temp, change.target); err != nil {
				if change.hadOld {
					_ = os.Rename(change.backup, change.target)
					change.backup = ""
				}
				rollback(i)
				cleanupStages()
				return err
			}
			change.temp = ""
		}
		if err := syncDirectory(filepath.Dir(change.target)); err != nil {
			rollback(i + 1)
			cleanupStages()
			return err
		}
	}
	for _, apply := range postApply {
		if apply == nil {
			continue
		}
		if err := apply(); err != nil {
			rollback(len(changes))
			cleanupStages()
			return err
		}
	}
	for _, change := range changes {
		if change.backup != "" {
			if err := os.Remove(change.backup); err != nil {
				log.Printf("WARN: unable to remove restore rollback file %s: %v", change.backup, err)
			}
		}
	}
	return nil
}

func restoreDeletedTarget(name, configDir, dataDir string) (string, error) {
	switch {
	case name == "server.yml" || name == "secrets.yml" || strings.HasPrefix(name, "server.d/") || strings.HasPrefix(name, "assets/") || strings.HasPrefix(name, "template/") || strings.HasPrefix(name, "ssl/") || strings.HasPrefix(name, "security/"):
		return filepath.Join(configDir, filepath.FromSlash(name)), nil
	case strings.HasPrefix(name, "ssl-external/"):
		parts := strings.Split(filepath.ToSlash(name), "/")
		if len(parts) != 3 {
			return "", fmt.Errorf("invalid deleted external TLS path %q", name)
		}
		return filepath.Join(configDir, "ssl", parts[2]), nil
	case name == "server.db":
		return "", nil
	case strings.HasPrefix(name, "data/"):
		return filepath.Join(dataDir, filepath.FromSlash(strings.TrimPrefix(name, "data/"))), nil
	default:
		return "", fmt.Errorf("unsupported deleted path in backup: %s", name)
	}
}

func ensureNoSymlinkParents(root, directory string) error {
	rootAbs, err := filepath.Abs(root)
	if err != nil {
		return err
	}
	directoryAbs, err := filepath.Abs(directory)
	if err != nil {
		return err
	}
	relative, err := filepath.Rel(rootAbs, directoryAbs)
	if err != nil || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
		return errors.New("restore directory escaped its allowed root")
	}
	if info, err := os.Lstat(rootAbs); err == nil && info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("restore root is a symlink: %s", rootAbs)
	}
	current := rootAbs
	if relative != "." {
		for _, part := range strings.Split(relative, string(filepath.Separator)) {
			current = filepath.Join(current, part)
			info, err := os.Lstat(current)
			if err == nil && info.Mode()&os.ModeSymlink != 0 {
				return fmt.Errorf("restore path contains a symlink: %s", current)
			}
			if err != nil && !os.IsNotExist(err) {
				return err
			}
		}
	}
	return os.MkdirAll(directoryAbs, backupDirectoryMode())
}

func syncDirectory(path string) error {
	directory, err := os.Open(path)
	if err != nil {
		return err
	}
	defer directory.Close()
	return directory.Sync()
}

func complianceModeEnabled(values map[string]any) bool {
	standards, _ := nestedConfigValue(values, "server", "compliance").(map[string]any)
	for _, value := range standards {
		if enabled, ok := value.(bool); ok && enabled {
			return true
		}
	}
	return false
}

func recordBackupAudit(ctx context.Context, cfg *config.Config, dataDir, action, target string, details map[string]string) error {
	store, err := openDatabase(cfg, dataDir, nil)
	if err != nil {
		return err
	}
	defer store.Close()
	return store.RecordSecurityAuditEvent(ctx, action, "backup", target, "", details)
}
