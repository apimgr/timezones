package app

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/apimgr/timezones/src/backup"
	"github.com/apimgr/timezones/src/config"
	"gopkg.in/yaml.v3"
)

func TestParseManualBackupOptions(t *testing.T) {
	options, err := parseManualBackupOptions([]string{"weekly.tar.gz", "--include-ssl", "--include-data"})
	if err != nil {
		t.Fatal(err)
	}
	if options.filename != "weekly.tar.gz" || !options.includeSSL || !options.includeData {
		t.Fatalf("unexpected options: %#v", options)
	}
	for _, args := range [][]string{{"one", "two"}, {"--password", "secret"}} {
		if _, err := parseManualBackupOptions(args); err == nil {
			t.Fatalf("expected invalid options for %q", args)
		}
	}
}

func TestManualBackupsUseDailyRetentionOnSpecialDates(t *testing.T) {
	sunday := time.Date(2026, time.November, 29, 1, 0, 0, 0, time.UTC)
	if got := fullBackupRetentionKind(sunday, true); got != "daily" {
		t.Fatalf("timestamped manual backup retention kind = %q, want daily", got)
	}
	if got := fullBackupRetentionKind(sunday, false); got != "weekly" {
		t.Fatalf("scheduled Sunday backup retention kind = %q, want weekly", got)
	}
	newYearSunday := time.Date(2023, time.January, 1, 1, 0, 0, 0, time.UTC)
	if got := fullBackupRetentionKind(newYearSunday, true); got != "daily" {
		t.Fatalf("timestamped manual New Year's backup retention kind = %q, want daily", got)
	}
}

func TestCreateManualBackupCapturesAndVerifiesConfiguredFiles(t *testing.T) {
	root := projectTempDir(t)
	configDir := filepath.Join(root, "config")
	dataDir := filepath.Join(root, "data")
	backupDir := filepath.Join(root, "backup")
	for _, directory := range []string{configDir, dataDir, backupDir} {
		if err := os.MkdirAll(directory, 0700); err != nil {
			t.Fatal(err)
		}
	}
	write := func(relative, contents string) {
		t.Helper()
		path := filepath.Join(configDir, filepath.FromSlash(relative))
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(contents), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("server.yml", "server:\n  mode: production\n")
	write("secrets.yml", "server:\n  token: synthetic-operator-token\n")
	write("server.d/extra.yml", "server:\n  address: 127.0.0.1\n")
	write("assets/logo.svg", "<svg></svg>")
	write("template/contact.html", "contact template")
	write("ssl/cert.pem", "test certificate")
	dataFile := filepath.Join(dataDir, "exports", "zones.json")
	if err := os.MkdirAll(filepath.Dir(dataFile), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dataFile, []byte("[]"), 0600); err != nil {
		t.Fatal(err)
	}

	cfg := config.DefaultConfig()
	t.Setenv("DATABASE_DIR", filepath.Join(dataDir, "db"))
	store, err := openDatabase(cfg, dataDir, nil)
	if err != nil {
		t.Fatalf("initialize backup database: %v", err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	if err := createManualBackup(context.Background(), cfg, configDir, dataDir, backupDir, manualBackupOptions{includeSSL: true, includeData: true}, nil, nil); err != nil {
		t.Fatalf("create manual backup: %v", err)
	}
	entries, err := os.ReadDir(backupDir)
	if err != nil || len(entries) != 1 {
		t.Fatalf("backup directory entries = %v, %v; want one verified archive", entries, err)
	}
	archivePath := filepath.Join(backupDir, entries[0].Name())
	archiveBytes, err := os.ReadFile(archivePath)
	if err != nil {
		t.Fatal(err)
	}
	opened, err := backup.Open(context.Background(), archiveBytes, "", backup.DefaultLimits())
	if err != nil {
		t.Fatalf("open created backup: %v", err)
	}
	for _, path := range []string{"server.yml", "secrets.yml", "server.d/extra.yml", "assets/logo.svg", "template/contact.html", "ssl/cert.pem", "data/exports/zones.json", "server.db"} {
		if _, exists := opened.Files[path]; !exists {
			t.Errorf("backup omitted %s", path)
		}
	}
	var secretValues map[string]any
	if err := yaml.Unmarshal(opened.Files["secrets.yml"].Data, &secretValues); err != nil {
		t.Fatal(err)
	}
	if token := secretValues["server"].(map[string]any)["token"]; token != "" {
		t.Errorf("backup copy retained an operator token: %v", token)
	}
	if err := runBackupMaintenance("test", configDir, dataDir, backupDir, nil); err != nil {
		t.Fatalf("verify newest manual backup through maintenance command: %v", err)
	}
	if err := os.WriteFile(filepath.Join(configDir, "server.yml"), []byte("server:\n  mode: development\n"), 0600); err != nil {
		t.Fatal(err)
	}
	setConfigValue(cfg.Values, "synthetic-operator-token", "server", "token")
	previousStdin := os.Stdin
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := writer.WriteString("RESTORE\n"); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	os.Stdin = reader
	restoreErr := restoreManualBackup(context.Background(), "restore", cfg, configDir, dataDir, backupDir, archivePath, nil, nil)
	os.Stdin = previousStdin
	_ = reader.Close()
	if restoreErr != nil {
		t.Fatalf("restore manual backup: %v", restoreErr)
	}
	restoredConfig, err := os.ReadFile(filepath.Join(configDir, "server.yml"))
	if err != nil || !strings.Contains(string(restoredConfig), "mode: production") {
		t.Fatalf("restored server configuration = %q, %v", restoredConfig, err)
	}
	restoredSecrets, err := os.ReadFile(filepath.Join(configDir, "secrets.yml"))
	if err != nil || !strings.Contains(string(restoredSecrets), "token: synthetic-operator-token") {
		t.Fatalf("restored operator token was not preserved: %q, %v", restoredSecrets, err)
	}
	setConfigValue(cfg.Values, 100, "server", "maintenance", "cleanup", "disk_threshold")
	if err := createScheduledBackup(context.Background(), cfg, configDir, dataDir, backupDir, "daily", nil, nil); err != nil {
		t.Fatalf("create scheduled daily backups: %v", err)
	}
	if err := createScheduledBackup(context.Background(), cfg, configDir, dataDir, backupDir, "hourly", nil, nil); err != nil {
		t.Fatalf("create scheduled hourly backup: %v", err)
	}
	entries, err = os.ReadDir(backupDir)
	if err != nil {
		t.Fatal(err)
	}
	foundDaily, foundHourly, foundScheduledFull := false, false, false
	for _, entry := range entries {
		name := entry.Name()
		foundDaily = foundDaily || name == "timezones-daily.tar.gz"
		foundHourly = foundHourly || name == "timezones-hourly.tar.gz"
		foundScheduledFull = foundScheduledFull || strings.HasPrefix(name, "timezones_backup_")
	}
	if !foundDaily || !foundHourly || !foundScheduledFull {
		t.Fatalf("scheduled archive set missing outputs: daily=%t hourly=%t full=%t entries=%v", foundDaily, foundHourly, foundScheduledFull, entries)
	}
}

func TestBlankServerTokenOnlyChangesCopy(t *testing.T) {
	input := []byte("server:\n  token: original\n  name: example\n")
	got, err := blankServerToken(input)
	if err != nil {
		t.Fatal(err)
	}
	var values map[string]any
	if err := yaml.Unmarshal(got, &values); err != nil {
		t.Fatal(err)
	}
	server := values["server"].(map[string]any)
	if server["token"] != "" || server["name"] != "example" {
		t.Fatalf("unexpected sanitized config: %#v", server)
	}
	if !strings.Contains(string(input), "token: original") {
		t.Fatal("input bytes were modified")
	}
}

func TestPreserveRestoreOperatorToken(t *testing.T) {
	files := map[string]backup.File{
		"server.yml":  {Path: "server.yml", Data: []byte("server:\n  token: archive-token\n  name: test\n"), Mode: 0644},
		"secrets.yml": {Path: "secrets.yml", Data: []byte("server:\n  token: archive-token\n  backup:\n    encryption_password: secret\n"), Mode: 0600},
	}
	got, err := preserveRestoreOperatorToken(files, "target-token")
	if err != nil {
		t.Fatal(err)
	}
	for name, file := range got {
		var values map[string]any
		if err := yaml.Unmarshal(file.Data, &values); err != nil {
			t.Fatal(err)
		}
		server := values["server"].(map[string]any)
		if name == "server.yml" {
			if _, exists := server["token"]; exists {
				t.Fatal("restored server.yml retained a token")
			}
		} else if server["token"] != "target-token" {
			t.Fatalf("restored secret token = %#v", server["token"])
		}
	}
	if strings.Contains(string(files["secrets.yml"].Data), "target-token") {
		t.Fatal("source backup content was mutated")
	}
}

func TestRestoreLimitsAndByteSizes(t *testing.T) {
	for _, test := range []struct {
		input string
		want  int64
	}{{"1G", 1 << 30}, {"512MiB", 512 << 20}, {"100", 100}} {
		got, err := parseConfiguredByteLimit(test.input)
		if err != nil || got != test.want {
			t.Fatalf("parseConfiguredByteLimit(%q) = %d, %v; want %d", test.input, got, err, test.want)
		}
	}
	for _, input := range []string{"1.5G", "1Gjunk", "-2", "9223372036854775807T"} {
		if _, err := parseConfiguredByteLimit(input); err == nil {
			t.Fatalf("parseConfiguredByteLimit(%q) unexpectedly succeeded", input)
		}
	}
	limits, err := restoreLimits(nil)
	if err != nil || limits != backup.DefaultRestoreLimits() {
		t.Fatalf("restoreLimits defaults = %#v, %v", limits, err)
	}
	configured, err := restoreLimits(map[string]any{"server": map[string]any{"restore": map[string]any{
		"max_archive_size": "24GB", "max_expanded_size": "60GB", "max_files": 1200, "max_path_length": 2048,
	}}})
	if err != nil {
		t.Fatalf("restoreLimits configured values: %v", err)
	}
	if configured.MaxArchiveSize != 24<<30 || configured.MaxExpandedSize != 60<<30 || configured.MaxFiles != 1200 || configured.MaxPathLength != 2048 {
		t.Fatalf("configured restore limits = %#v", configured)
	}
	if configured.MaxRatio < 60<<30 || configured.MaxFileSize < 60<<30 {
		t.Fatalf("restore limits applied an undocumented ratio or file-size cap: %#v", configured)
	}
}

func TestRestoreTargetsIncludeSecurityKeyMaterials(t *testing.T) {
	root := t.TempDir()
	configDir := filepath.Join(root, "config")
	dataDir := filepath.Join(root, "data")
	files := map[string]backup.File{
		"security/pgp.pub.asc":      {Path: "security/pgp.pub.asc", Data: []byte("public"), Mode: 0644},
		"security/pgp.priv.asc.enc": {Path: "security/pgp.priv.asc.enc", Data: []byte("private"), Mode: 0644},
		"security/keyservers.state": {Path: "security/keyservers.state", Data: []byte("state"), Mode: 0644},
	}
	targets, remoteDatabase, err := restoreTargets(files, backup.Manifest{}, config.DefaultConfig(), configDir, dataDir, true)
	if err != nil {
		t.Fatal(err)
	}
	if remoteDatabase != nil {
		t.Fatal("unexpected remote database seed")
	}
	for name, file := range files {
		target := filepath.Join(configDir, filepath.FromSlash(name))
		got, exists := targets[target]
		if !exists || string(got.Data) != string(file.Data) {
			t.Errorf("restore target for %s = %#v, exists %t", name, got, exists)
		}
		wantMode := os.FileMode(0644)
		if name == "security/pgp.priv.asc.enc" {
			wantMode = 0600
		}
		if os.FileMode(got.Mode) != wantMode {
			t.Errorf("restore mode for %s = %o; want %o", name, got.Mode, wantMode)
		}
		deletedTarget, err := restoreDeletedTarget(name, configDir, dataDir)
		if err != nil || deletedTarget != target {
			t.Errorf("deleted restore target for %s = %q, %v; want %q", name, deletedTarget, err, target)
		}
	}
}

func TestRestoreTargetsSeedRemoteDatabaseOnlyWhenEmpty(t *testing.T) {
	root := t.TempDir()
	configDir := filepath.Join(root, "config")
	dataDir := filepath.Join(root, "data")
	cfg := config.DefaultConfig()
	cfg.Server.Database["driver"] = "libsql"
	files := map[string]backup.File{"server.db": {Path: "server.db", Data: []byte("database")}}
	_, remoteDatabase, err := restoreTargets(files, backup.Manifest{}, cfg, configDir, dataDir, true)
	if err != nil || remoteDatabase == nil || string(remoteDatabase.Data) != "database" {
		t.Fatalf("empty remote database seed = %#v, %v", remoteDatabase, err)
	}
	targets, remoteDatabase, err := restoreTargets(files, backup.Manifest{}, cfg, configDir, dataDir, false)
	if err != nil || remoteDatabase != nil || len(targets) != 0 {
		t.Fatalf("populated remote database restore targets = %#v, %#v, %v", targets, remoteDatabase, err)
	}
}

func TestComplianceModeEnabled(t *testing.T) {
	if complianceModeEnabled(map[string]any{"server": map[string]any{"compliance": map[string]any{"gdpr": false, "hipaa": true}}}) != true {
		t.Fatal("expected any enabled compliance standard to activate compliance mode")
	}
	if complianceModeEnabled(map[string]any{"server": map[string]any{"compliance": map[string]any{"gdpr": false}}}) {
		t.Fatal("disabled standards activated compliance mode")
	}
}

func TestSecureStagingPathRejectsTraversal(t *testing.T) {
	root := t.TempDir()
	for _, name := range []string{"../outside", "/absolute/path", "a/../../outside"} {
		if _, err := secureStagingPath(root, name); err == nil {
			t.Fatalf("secureStagingPath accepted %q", name)
		}
	}
	got, err := secureStagingPath(root, "server.d/settings.yml")
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Dir(got) != filepath.Join(root, "server.d") {
		t.Fatalf("unexpected safe path: %s", got)
	}
}

func TestResolveBackupOutputNamesAndExtensions(t *testing.T) {
	dir := t.TempDir()
	created := time.Date(2026, 11, 26, 12, 34, 56, 0, time.UTC)
	got, err := resolveBackupOutput(dir, "", created, true)
	if err != nil || filepath.Base(got) != "timezones_backup_2026-11-26_123456.tar.gz.enc" {
		t.Fatalf("encrypted default path = %q, %v", got, err)
	}
	if _, err := resolveBackupOutput(dir, "wrong.tar.gz", created, true); err == nil {
		t.Fatal("accepted filename extension that disagrees with encryption")
	}
	if _, err := resolveBackupOutput(dir, "../escape", created, false); err == nil {
		t.Fatal("accepted parent traversal in filename")
	}
}

func TestScheduledBackupRetentionKeepsNewestDaily(t *testing.T) {
	root := t.TempDir()
	backupDir := filepath.Join(root, "backups")
	dataDir := filepath.Join(root, "data")
	if err := os.MkdirAll(backupDir, 0700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{
		"timezones_backup_2026-11-20.tar.gz",
		"timezones_backup_2026-11-21.tar.gz",
		"timezones_backup_2026-11-23.tar.gz",
	} {
		if err := os.WriteFile(filepath.Join(backupDir, name), []byte("archive"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(backupDir, "timezones-daily.tar.gz"), []byte("invalid incremental"), 0600); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{Values: map[string]any{
		"server": map[string]any{
			"database": map[string]any{"driver": "sqlite"},
			"backup":   map[string]any{"retention": map[string]any{"max_backups": 1}},
		},
	}}
	if err := cleanupScheduledBackups(t.Context(), cfg, dataDir, backupDir, ""); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"timezones_backup_2026-11-20.tar.gz", "timezones_backup_2026-11-21.tar.gz"} {
		if _, err := os.Stat(filepath.Join(backupDir, name)); !os.IsNotExist(err) {
			t.Fatalf("older daily backup %s was retained: %v", name, err)
		}
	}
	if _, err := os.Stat(filepath.Join(backupDir, "timezones_backup_2026-11-23.tar.gz")); err != nil {
		t.Fatalf("newest daily backup was removed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(backupDir, "timezones-daily.tar.gz")); err != nil {
		t.Fatalf("incremental backup was removed: %v", err)
	}
}

func TestRetentionProtectsEncryptedIncrementalBaseAfterPasswordChange(t *testing.T) {
	root := t.TempDir()
	backupDir := filepath.Join(root, "backups")
	dataDir := filepath.Join(root, "data")
	if err := os.MkdirAll(backupDir, 0700); err != nil {
		t.Fatal(err)
	}
	baseName := "timezones_backup_2026-11-20.tar.gz.enc"
	baseAt := time.Date(2026, 11, 20, 2, 0, 0, 0, time.UTC)
	baseFiles := []backup.File{{Path: "server.yml", Data: []byte("server: {}"), Mode: 0600, ModTime: baseAt}}
	baseData, _, err := backup.Create(t.Context(), backup.CreateOptions{
		Files: baseFiles, AppVersion: Version, CreatedBy: "test", SnapshotAt: baseAt, CreatedAt: baseAt, Password: "old-password",
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(backupDir, baseName), baseData, 0600); err != nil {
		t.Fatal(err)
	}
	changedAt := baseAt.Add(24 * time.Hour)
	incremental, _, err := backup.Create(t.Context(), backup.CreateOptions{
		Files:      []backup.File{{Path: "server.yml", Data: []byte("server: changed"), Mode: 0600, ModTime: changedAt}},
		AppVersion: Version, CreatedBy: "test", SnapshotAt: changedAt, CreatedAt: changedAt, Password: "old-password",
		BaseArchive: baseData, BaseName: baseName,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(backupDir, "timezones-daily.tar.gz.enc"), incremental, 0600); err != nil {
		t.Fatal(err)
	}
	latestAt := time.Date(2026, 11, 23, 2, 0, 0, 0, time.UTC)
	latest, _, err := backup.Create(t.Context(), backup.CreateOptions{
		Files: baseFiles, AppVersion: Version, CreatedBy: "test", SnapshotAt: latestAt, CreatedAt: latestAt, Password: "old-password",
	})
	if err != nil {
		t.Fatal(err)
	}
	latestName := "timezones_backup_2026-11-23.tar.gz.enc"
	if err := os.WriteFile(filepath.Join(backupDir, latestName), latest, 0600); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{Values: map[string]any{
		"server": map[string]any{
			"database": map[string]any{"driver": "sqlite"},
			"backup":   map[string]any{"retention": map[string]any{"max_backups": 1}},
		},
	}}
	if err := cleanupScheduledBackups(t.Context(), cfg, dataDir, backupDir, "new-password"); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{baseName, latestName, "timezones-daily.tar.gz.enc"} {
		if _, err := os.Stat(filepath.Join(backupDir, name)); err != nil {
			t.Fatalf("retention removed protected backup %s: %v", name, err)
		}
	}
}

func TestLatestFullBackupUsesSnapshotTime(t *testing.T) {
	root := t.TempDir()
	for _, item := range []struct {
		name string
		at   time.Time
	}{{"timezones_backup_2026-11-20.tar.gz", time.Date(2026, 11, 20, 2, 0, 0, 0, time.UTC)}, {"timezones_backup_2026-11-21.tar.gz", time.Date(2026, 11, 21, 2, 0, 0, 0, time.UTC)}} {
		data, _, err := backup.Create(t.Context(), backup.CreateOptions{
			Files:      []backup.File{{Path: "server.yml", Data: []byte("server: {}"), Mode: 0600, ModTime: item.at}},
			AppVersion: Version, CreatedBy: "test", SnapshotAt: item.at, CreatedAt: item.at,
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, item.name), data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	got, err := latestFullBackup(t.Context(), root, "")
	if err != nil || got == nil || filepath.Base(got.path) != "timezones_backup_2026-11-21.tar.gz" {
		t.Fatalf("latest full backup = %#v, %v", got, err)
	}
}

func TestSQLIdentifierValidation(t *testing.T) {
	for _, value := range []string{"owners", "table_1", "SrvTokens"} {
		if !validSQLIdentifier(value) {
			t.Errorf("validSQLIdentifier(%q) = false", value)
		}
	}
	for _, value := range []string{"", "1table", "name;DROP", "two words", "table.name"} {
		if validSQLIdentifier(value) {
			t.Errorf("validSQLIdentifier(%q) = true", value)
		}
	}
}

func TestRestoreApplyRollsBackWhenPostApplyFails(t *testing.T) {
	root := t.TempDir()
	configDir := filepath.Join(root, "config")
	dataDir := filepath.Join(root, "data")
	if err := os.MkdirAll(configDir, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(configDir, "server.yml")
	if err := os.WriteFile(path, []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}
	targets := map[string]backup.File{path: {Path: "server.yml", Data: []byte("replacement"), Mode: 0600}}
	err := applyRestoreTargets(t.Context(), targets, nil, configDir, dataDir, nil, func() error {
		return errors.New("remote seed failed")
	})
	if err == nil {
		t.Fatal("expected post-apply failure")
	}
	got, err := os.ReadFile(path)
	if err != nil || string(got) != "original" {
		t.Fatalf("restore files were not rolled back after post-apply failure: %q, %v", got, err)
	}
}

func TestRestoreApplyRollsBackEarlierFilesWhenLaterTargetIsInvalid(t *testing.T) {
	root := t.TempDir()
	configDir := filepath.Join(root, "config")
	dataDir := filepath.Join(root, "data")
	if err := os.MkdirAll(configDir, 0700); err != nil {
		t.Fatal(err)
	}
	first := filepath.Join(configDir, "server.yml")
	if err := os.WriteFile(first, []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(root, "outside"), filepath.Join(configDir, "blocked")); err != nil {
		t.Fatal(err)
	}
	targets := map[string]backup.File{
		first: {Path: "server.yml", Data: []byte("replacement"), Mode: 0600},
		filepath.Join(configDir, "blocked", "file"): {Path: "bad", Data: []byte("bad"), Mode: 0600},
	}
	if err := applyRestoreTargets(t.Context(), targets, nil, configDir, dataDir, nil); err == nil {
		t.Fatal("expected symlink parent validation error")
	}
	got, err := os.ReadFile(first)
	if err != nil || string(got) != "original" {
		t.Fatalf("earlier target was not rolled back: %q, %v", got, err)
	}
}
