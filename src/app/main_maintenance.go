package app

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/apimgr/timezones/src/blocklist"
	"github.com/apimgr/timezones/src/config"
	"github.com/apimgr/timezones/src/database"
	"github.com/apimgr/timezones/src/geoip"
	"github.com/apimgr/timezones/src/paths"
	"github.com/apimgr/timezones/src/server"
	"github.com/apimgr/timezones/src/ssl"
	"golang.org/x/term"
	"gopkg.in/yaml.v3"
)

func runTokenMaintenance(configDir, dataDir string, arguments []string) error {
	command := ""
	args := make([]string, 0, len(arguments))
	skipConfirmation := false
	for _, argument := range arguments {
		if argument == "--yes" || argument == "-y" {
			skipConfirmation = true
			continue
		}
		args = append(args, argument)
	}
	if len(args) > 0 {
		command, args = args[0], args[1:]
	}
	if command != "list" && command != "revoke" {
		return errors.New(maintenanceText(nil, "token_usage"))
	}
	if command == "list" && len(args) != 0 || command == "revoke" && len(args) != 1 {
		return errors.New(maintenanceText(nil, "token_usage"))
	}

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
	configDir, err := paths.SafeDirPath(configDir)
	if err != nil {
		return fmt.Errorf("invalid config directory: %w", err)
	}
	dataDir, err = paths.SafeDirPath(dataDir)
	if err != nil {
		return fmt.Errorf("invalid data directory: %w", err)
	}
	if err := paths.EnsureDir(configDir); err != nil {
		return fmt.Errorf("prepare config directory: %w", err)
	}

	legacySecrets := map[string]string{}
	secretEvents := make([]string, 0)
	config.SetFirstStartDisclosure(func(token string) {
		fmt.Printf("%s: %s\n", maintenanceText(nil, "first_start_token_disclosure"), token)
	})
	config.SetLegacySecretImporter(func(name string, value any) error {
		legacySecrets[name] = fmt.Sprint(value)
		return nil
	})
	config.SetAuditSecretGeneratedWriter(func(event, key string) {
		secretEvents = append(secretEvents, event+"\x00"+key)
	})
	defer func() {
		config.SetFirstStartDisclosure(nil)
		config.SetLegacySecretImporter(nil)
		config.SetAuditSecretGeneratedWriter(nil)
	}()
	cfg, err := config.Load(filepath.Join(configDir, "server.yml"))
	if err != nil {
		return fmt.Errorf("load configuration: %w", err)
	}
	store, err := openDatabase(cfg, dataDir, legacySecrets)
	if err != nil {
		return fmt.Errorf("initialize database: %w", err)
	}
	defer func() { _ = store.Close() }()
	if err := persistLegacySecrets(store, cfg, legacySecrets); err != nil {
		return fmt.Errorf("migrate secrets: %w", err)
	}
	for _, event := range secretEvents {
		parts := strings.SplitN(event, "\x00", 2)
		if len(parts) == 2 {
			if err := writeSecretAuditEvent(store, cfg, parts[0], parts[1]); err != nil {
				return fmt.Errorf("audit generated secret: %w", err)
			}
		}
	}
	if err := authorizeMaintenanceOperator(cfg); err != nil {
		return err
	}

	ctx := context.Background()
	if command == "list" {
		entries, err := store.ListOperatorTokens(ctx)
		if err != nil {
			return fmt.Errorf("list tokens: %w", err)
		}
		writer := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
		fmt.Fprintln(writer, maintenanceText(cfg, "token_header"))
		for _, entry := range entries {
			name := "-"
			if entry.Name != nil && *entry.Name != "" {
				name = *entry.Name
			}
			lastUsed := "-"
			if entry.LastUsedAt != nil {
				lastUsed = time.Unix(*entry.LastUsedAt, 0).UTC().Format(time.RFC3339)
			}
			fmt.Fprintf(writer, "%s\t%s\t%s\t%s\t%s\t%s\t%s\n", entry.Prefix, entry.Kind, entry.OwnerID, name, time.Unix(entry.CreatedAt, 0).UTC().Format(time.RFC3339), lastUsed, operatorTokenStatus(entry))
		}
		return writer.Flush()
	}

	entry, err := store.FindOperatorTokenByPrefix(ctx, args[0])
	if err != nil {
		return fmt.Errorf("resolve token prefix: %w", err)
	}
	confirmation := entry.Prefix
	if entry.Kind == "primary" {
		confirmation = entry.OwnerID
	}
	if !skipConfirmation {
		if err := requireTypedConfirmation(maintenanceFormat(cfg, "token_confirm", map[string]string{"kind": entry.Kind, "prefix": entry.Prefix, "confirmation": confirmation}), confirmation); err != nil {
			return err
		}
	}
	if entry.Kind == "primary" {
		tokens, resources, err := store.RevokeOwner(ctx, entry.OwnerID, "cli", nil)
		if err != nil {
			return fmt.Errorf("revoke owner: %w", err)
		}
		fmt.Println(maintenanceFormat(cfg, "token_revoked_owner", map[string]string{"owner": entry.OwnerID, "tokens": fmt.Sprint(tokens), "resources": fmt.Sprint(resources)}))
		return nil
	}
	if err := store.RevokeLinkedToken(ctx, entry.OwnerID, entry.ID, "operator_revoke", "cli"); err != nil {
		return fmt.Errorf("revoke linked token: %w", err)
	}
	fmt.Println(maintenanceFormat(cfg, "token_revoked_linked", map[string]string{"prefix": entry.Prefix}))
	return nil
}

func runSchedulerMaintenance(configDir, dataDir string, arguments []string) error {
	if len(arguments) == 0 {
		return errors.New(maintenanceText(nil, "scheduler_usage"))
	}
	command := arguments[0]
	if (command == "list" && len(arguments) != 1) || (command != "list" && len(arguments) != 2) {
		return errors.New(maintenanceText(nil, "scheduler_usage"))
	}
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
		return fmt.Errorf("invalid config directory: %w", err)
	}
	dataDir, err = paths.SafeDirPath(dataDir)
	if err != nil {
		return fmt.Errorf("invalid data directory: %w", err)
	}
	legacySecrets := map[string]string{}
	secretEvents := []string{}
	config.SetFirstStartDisclosure(func(token string) {
		fmt.Printf("%s: %s\n", maintenanceText(nil, "first_start_token_disclosure"), token)
	})
	config.SetLegacySecretImporter(func(name string, value any) error { legacySecrets[name] = fmt.Sprint(value); return nil })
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
	store, err := openDatabase(cfg, dataDir, legacySecrets)
	if err != nil {
		return fmt.Errorf("open database: %w", err)
	}
	defer func() {
		if closeErr := store.Close(); closeErr != nil {
			log.Printf("database close failed: %v", closeErr)
		}
	}()
	if err := persistLegacySecrets(store, cfg, legacySecrets); err != nil {
		return err
	}
	for _, event := range secretEvents {
		parts := strings.SplitN(event, "\x00", 2)
		if len(parts) == 2 {
			if err := writeSecretAuditEvent(store, cfg, parts[0], parts[1]); err != nil {
				return err
			}
		}
	}
	if err := authorizeMaintenanceOperator(cfg); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
	defer cancel()
	tasks, err := store.SchedulerTasks(ctx)
	if err != nil {
		return fmt.Errorf("load scheduler tasks: %w", err)
	}
	if command == "list" {
		writer := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
		fmt.Fprintln(writer, maintenanceText(cfg, "scheduler_header"))
		for _, task := range tasks {
			fmt.Fprintf(writer, "%s\t%t\t%s\t%s\t%s\t%s\n", task.ID, task.Enabled, task.Schedule, schedulerTimestamp(task.LastRun), schedulerTimestamp(task.NextRun), schedulerStatus(&task))
		}
		return writer.Flush()
	}
	id := arguments[1]
	var task *database.SchedulerTask
	for i := range tasks {
		if tasks[i].ID == id {
			task = &tasks[i]
			break
		}
	}
	if task == nil {
		return errors.New(maintenanceFormat(cfg, "scheduler_unknown_task", map[string]string{"id": id}))
	}
	switch command {
	case "show":
		fmt.Println(maintenanceFormat(cfg, "scheduler_show", map[string]string{"id": task.ID, "name": task.Name, "enabled": fmt.Sprint(task.Enabled), "schedule": task.Schedule, "last": schedulerTimestamp(task.LastRun), "next": schedulerTimestamp(task.NextRun), "status": schedulerStatus(task), "success": fmt.Sprint(task.RunCount), "failed": fmt.Sprint(task.FailCount)}))
		return nil
	case "history":
		runs, err := store.SchedulerHistory(ctx, id, 100)
		if err != nil {
			return fmt.Errorf("read scheduler history: %w", err)
		}
		writer := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
		fmt.Fprintln(writer, maintenanceText(cfg, "scheduler_history_header"))
		for _, run := range runs {
			finished := "-"
			if run.FinishedAt != nil {
				finished = time.Unix(*run.FinishedAt, 0).UTC().Format(time.RFC3339)
			}
			duration := "-"
			if run.DurationMS != nil {
				duration = time.Duration(*run.DurationMS * int64(time.Millisecond)).String()
			}
			message := "-"
			if run.Error != nil {
				message = *run.Error
			}
			fmt.Fprintf(writer, "%s\t%s\t%s\t%s\t%s\n", time.Unix(run.StartedAt, 0).UTC().Format(time.RFC3339), finished, duration, run.Status, message)
		}
		return writer.Flush()
	case "enable", "disable":
		enabled := command == "enable"
		if !enabled && !schedulerTaskCanDisable(id) {
			return errors.New(maintenanceFormat(cfg, "scheduler_task_required", map[string]string{"id": id}))
		}
		if task.Enabled == enabled {
			return errors.New(maintenanceFormat(cfg, "scheduler_task_already", map[string]string{"id": id, "enabled": fmt.Sprint(enabled)}))
		}
		if err := saveSchedulerEnabled(configDir, id, enabled); err != nil {
			return err
		}
		if err := store.SetSchedulerEnabled(ctx, id, enabled); err != nil {
			return fmt.Errorf("update scheduler state: %w", err)
		}
		action := "scheduler.task_disabled"
		if enabled {
			action = "scheduler.task_enabled"
		}
		if err := store.RecordSchedulerAudit(ctx, action, id, map[string]string{"old_enabled": fmt.Sprint(task.Enabled), "new_enabled": fmt.Sprint(enabled)}); err != nil {
			return fmt.Errorf("audit scheduler change: %w", err)
		}
		fmt.Println(maintenanceFormat(cfg, "scheduler_task_changed", map[string]string{"id": id, "enabled": fmt.Sprint(enabled)}))
		return nil
	case "run":
		started := time.Now().UTC()
		runID, err := store.BeginSchedulerRun(ctx, id, started)
		if err != nil {
			return fmt.Errorf("start scheduler history: %w", err)
		}
		runErr := func() (runErr error) {
			defer func() {
				if recovered := recover(); recovered != nil {
					runErr = fmt.Errorf("task panic: %v", recovered)
				}
			}()
			return runMaintenanceSchedulerTask(ctx, id, cfg, store, configDir, dataDir)
		}()
		status := "success"
		message := ""
		if runErr != nil {
			status = "failed"
			message = runErr.Error()
		}
		if err := store.FinishSchedulerRun(context.Background(), runID, id, status, message, started, time.Now().UTC()); err != nil {
			return fmt.Errorf("finish scheduler history: %w", err)
		}
		if err := store.RecordSchedulerAudit(ctx, "scheduler.task_manual_run", id, map[string]string{"success": fmt.Sprint(runErr == nil)}); err != nil {
			return fmt.Errorf("audit scheduler run: %w", err)
		}
		if runErr != nil {
			return errors.New(maintenanceFormat(cfg, "scheduler_run_failed", map[string]string{"id": id, "error": runErr.Error()}))
		}
		fmt.Println(maintenanceFormat(cfg, "scheduler_run_complete", map[string]string{"id": id}))
		return nil
	default:
		return errors.New(maintenanceText(cfg, "scheduler_unknown_command"))
	}
}

func schedulerTimestamp(value *int64) string {
	if value == nil {
		return "-"
	}
	return time.Unix(*value, 0).UTC().Format(time.RFC3339)
}
func schedulerStatus(task *database.SchedulerTask) string {
	if task.LastStatus == nil {
		return maintenanceText(nil, "scheduler_status_pending")
	}
	switch *task.LastStatus {
	case "success", "failed":
		return maintenanceText(nil, "scheduler_status_"+*task.LastStatus)
	default:
		return *task.LastStatus
	}
}

func writeAtomic(path string, content []byte, mode os.FileMode) error {
	directory := filepath.Dir(path)
	if err := os.MkdirAll(directory, 0755); err != nil {
		return err
	}
	file, err := os.CreateTemp(directory, ".timezones-*.tmp")
	if err != nil {
		return err
	}
	temporary := file.Name()
	defer os.Remove(temporary)
	if err := file.Chmod(mode); err != nil {
		_ = file.Close()
		return err
	}
	if _, err := file.Write(content); err != nil {
		_ = file.Close()
		return err
	}
	if err := file.Sync(); err != nil {
		_ = file.Close()
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	if err := os.Rename(temporary, path); err != nil {
		return err
	}
	directoryFile, err := os.Open(directory)
	if err != nil {
		return err
	}
	defer directoryFile.Close()
	return directoryFile.Sync()
}
func schedulerTaskCanDisable(id string) bool {
	switch id {
	case "ssl_renewal", "security_cleanup", "keyserver_retry", "token_cleanup", "log_rotation", "healthcheck_self", "tor_health", "i2p_health":
		return false
	default:
		return true
	}
}

func runMaintenanceSchedulerTask(ctx context.Context, id string, cfg *config.Config, store *database.Store, configDir, dataDir string) error {
	switch id {
	case "geoip_update":
		geoIPDatabase, err := geoip.New(filepath.Join(dataDir, geoip.DatabaseDir))
		if err != nil {
			return err
		}
		defer geoIPDatabase.Close()
		geoIPDatabase.SetLogger(log.Printf)
		return geoIPDatabase.Update(ctx)
	case "blocklist_update":
		settings := blocklistConfigFromValues(cfg.Values)
		if err := blocklist.ValidateConfig(settings); err != nil {
			return err
		}
		manager, err := blocklist.New(filepath.Join(dataDir, "security", "blocklists"), settings, blocklist.WithTrustedNetworks(trustedProxyNetworks(cfg.Values)), blocklist.WithLogger(log.Printf))
		if err != nil {
			return err
		}
		defer manager.Close()
		return manager.Update(ctx)
	case "security_cleanup":
		if err := server.RecoverEncryptionKeyRotation(ctx, configDir, effectiveMaintenanceLogsDir(), cfg, store); err != nil {
			return err
		}
		if _, err := store.CleanupExpiredIPBlocks(ctx, time.Now()); err != nil {
			return err
		}
		retention := configInt(nestedConfigValue(cfg.Values, "server", "security", "reports", "retention_days"))
		if retention < 1 {
			retention = 365
		}
		if _, err := store.CleanupSecurityReports(ctx, retention, time.Now()); err != nil {
			return err
		}
		if _, err := store.CleanupCaptchaChallenges(ctx, time.Now().Unix()); err != nil {
			return err
		}
		app := server.New(nil, cfg, "127.0.0.1", "", Version, BuildDate, CommitID)
		app.SetDatabase(store)
		app.SetDataDir(dataDir)
		app.SetConfigDir(configDir)
		unlock := app.LockSecurityPGPKeypair()
		defer unlock()
		metadata, err := store.GetSecurityPGPMetadata(ctx)
		if err == database.ErrSecurityPGPMetadataUnavailable {
			return nil
		}
		if err != nil {
			return err
		}
		if metadata.LastRotatedAt == nil {
			return nil
		}
		rotated, err := time.Parse(time.RFC3339, *metadata.LastRotatedAt)
		if err != nil {
			return err
		}
		if time.Since(rotated) >= 30*24*time.Hour {
			path := filepath.Join(configDir, "security", "pgp.priv.old.asc.enc")
			if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
				return err
			}
		}
		return nil
	case "token_cleanup":
		if _, err := store.CleanupCaptchaChallenges(ctx, time.Now().Unix()); err != nil {
			return err
		}
		if err := store.FlushTokenUsage(ctx); err != nil {
			return err
		}
		_, err := store.PurgeIdleOwners(ctx, configInt(nestedConfigValue(cfg.Values, "server", "tokens", "idle_purge_days")))
		return err
	case "database_check", "healthcheck_self":
		return store.Ping(ctx)
	case "keyserver_retry":
		app := server.New(nil, cfg, "127.0.0.1", "", Version, BuildDate, CommitID)
		app.SetDatabase(store)
		app.SetDataDir(dataDir)
		app.SetConfigDir(configDir)
		return app.RetrySecurityPGPKeyservers(ctx)
	case "ssl_renewal":
		settings := sslConfigFromValues(cfg.Values, configDir)
		if !settings.LetsEncrypt.Enabled {
			return nil
		}
		settings.Enabled = true
		manager := ssl.NewManager(settings)
		if _, err := manager.GetTLSConfig(configuredDomains(settings.FQDN)); err != nil {
			return err
		}
		return manager.RenewCertificates(ctx, configuredDomains(settings.FQDN))
	case "backup_daily", "backup_hourly":
		_, _, backupDir, err := normalizeBackupDirectories(configDir, dataDir, "")
		if err != nil {
			return err
		}
		return createScheduledBackup(ctx, cfg, configDir, dataDir, backupDir, strings.TrimPrefix(id, "backup_"), map[string]string{}, nil)
	default:
		return errors.New(maintenanceFormat(cfg, "scheduler_task_unavailable", map[string]string{"id": id}))
	}
}

func saveSchedulerEnabled(configDir, taskID string, enabled bool) error {
	directory := filepath.Join(configDir, "yaml.d")
	if err := os.MkdirAll(directory, 0700); err != nil {
		return err
	}
	path := filepath.Join(directory, "maintenance.yml")
	document := yaml.Node{Kind: yaml.DocumentNode}
	if content, err := os.ReadFile(path); err == nil {
		if err := yaml.Unmarshal(content, &document); err != nil {
			return err
		}
	} else if !os.IsNotExist(err) {
		return err
	}
	if len(document.Content) == 0 {
		document.Content = []*yaml.Node{{Kind: yaml.MappingNode, Tag: "!!map"}}
	}
	root := document.Content[0]
	serverNode, err := ensureYAMLMapping(root, "server")
	if err != nil {
		return err
	}
	schedulerNode, err := ensureYAMLMapping(serverNode, "scheduler")
	if err != nil {
		return err
	}
	tasksNode, err := ensureYAMLMapping(schedulerNode, "tasks")
	if err != nil {
		return err
	}
	taskNode, err := ensureYAMLMapping(tasksNode, taskID)
	if err != nil {
		return err
	}
	enabledNode, err := ensureYAMLScalar(taskNode, "enabled")
	if err != nil {
		return err
	}
	enabledNode.Tag = "!!bool"
	enabledNode.Value = fmt.Sprint(enabled)
	content, err := yaml.Marshal(&document)
	if err != nil {
		return err
	}
	return writeAtomic(path, content, 0600)
}

func authorizeMaintenanceOperator(cfg *config.Config) error {
	return authorizeMaintenanceOperatorForUser(cfg, os.Geteuid() == 0)
}

func authorizeMaintenanceOperatorForUser(cfg *config.Config, isRoot bool) error {
	if isRoot {
		return nil
	}
	operatorToken := nestedConfigString(cfg.Values, "server", "token")
	if operatorToken == "" {
		return errors.New(maintenanceText(cfg, "operator_token_unavailable"))
	}
	fmt.Fprint(os.Stderr, maintenanceText(cfg, "operator_token_prompt"))
	var supplied []byte
	var err error
	if term.IsTerminal(int(syscall.Stdin)) {
		supplied, err = term.ReadPassword(int(syscall.Stdin))
		fmt.Fprintln(os.Stderr)
	} else {
		line, readErr := readMaintenanceLine()
		supplied, err = []byte(strings.TrimSpace(line)), readErr
	}
	if err != nil {
		return errors.New(maintenanceText(cfg, "operator_token_input_failed"))
	}
	if subtle.ConstantTimeCompare(supplied, []byte(operatorToken)) != 1 {
		return errors.New(maintenanceText(cfg, "operator_token_rejected"))
	}
	return nil
}

func requireTypedConfirmation(prompt, expected string) error {
	fmt.Fprintln(os.Stderr, prompt)
	line, err := readMaintenanceLine()
	if err != nil {
		return errors.New(maintenanceText(nil, "confirmation_input_failed"))
	}
	if strings.TrimSpace(line) != expected {
		return errors.New(maintenanceText(nil, "confirmation_mismatch"))
	}
	return nil
}

func readMaintenanceLine() (string, error) {
	line := make([]byte, 0, 256)
	tooLong := false
	for {
		var current [1]byte
		count, err := os.Stdin.Read(current[:])
		if count > 0 {
			if current[0] == '\n' {
				if tooLong {
					return "", errors.New(maintenanceText(nil, "input_too_long"))
				}
				return string(line), nil
			}
			if len(line) < 4096 {
				line = append(line, current[0])
			} else {
				tooLong = true
			}
		}
		if err != nil {
			return "", err
		}
	}
}

func nestedConfigString(values map[string]any, path ...string) string {
	var value any = values
	for _, part := range path {
		object, ok := value.(map[string]any)
		if !ok {
			return ""
		}
		value = object[part]
	}
	text, _ := value.(string)
	return strings.TrimSpace(text)
}

func operatorTokenStatus(entry database.OperatorTokenSummary) string {
	if entry.RevokedAt != nil {
		return maintenanceText(nil, "token_status_revoked")
	}
	if entry.ExpiresAt != nil && *entry.ExpiresAt <= time.Now().Unix() {
		return maintenanceText(nil, "token_status_expired")
	}
	return maintenanceText(nil, "token_status_active")
}
