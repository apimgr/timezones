package config

import (
	"bytes"
	"encoding/base64"
	"log"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// resetGlobalState clears the package-level current/configPath globals after
// each test so tests don't leak state into one another.
func resetGlobalState(t *testing.T) {
	t.Helper()
	t.Cleanup(func() {
		mu.Lock()
		current = nil
		configPath = ""
		mu.Unlock()
	})
}

// TestDefaultConfig spot-checks representative fields across every nested
// struct to catch accidental default-value regressions.
func TestDefaultConfig(t *testing.T) {
	cfg := DefaultConfig()
	if value, ok := valueAt(cfg.Values, "output.emoji"); !ok || value != true {
		t.Errorf("output.emoji default = %v, want true", value)
	}
	if value, ok := valueAt(cfg.Values, "output.color"); !ok || value != true {
		t.Errorf("output.color default = %v, want true", value)
	}

	if cfg.Server.Address != "[::]" {
		t.Errorf("Server.Address = %q, want %q", cfg.Server.Address, "[::]")
	}
	if cfg.Server.Mode != "production" {
		t.Errorf("Server.Mode = %q, want %q", cfg.Server.Mode, "production")
	}
	if !cfg.Server.Metrics.Enabled {
		t.Error("Server.Metrics.Enabled = false, want true")
	}
	if cfg.Server.Logging.Level != "info" {
		t.Errorf("Server.Logging.Level = %q, want %q", cfg.Server.Logging.Level, "info")
	}
	if cfg.WebUI.Theme != "dark" {
		t.Errorf("WebUI.Theme = %q, want %q", cfg.WebUI.Theme, "dark")
	}
	if len(cfg.WebRobots.Allow) != 2 {
		t.Errorf("WebRobots.Allow = %v, want 2 entries", cfg.WebRobots.Allow)
	}
	if got := nestedString(cfg.Values, "server.notifications.email.from.name"); got != "" {
		t.Errorf("SMTP from name = %q, want empty default", got)
	}
	if got := nestedString(cfg.Values, "server.notifications.email.from.email"); got != "" {
		t.Errorf("SMTP from email = %q, want empty default", got)
	}
	if _, exists := valueAt(cfg.Values, "server.notifications.email.smtp.from_name"); exists {
		t.Error("SMTP from name was placed under smtp instead of email.from")
	}
}

func TestSMTPFromEnvironmentOverridesCanonicalFields(t *testing.T) {
	resetGlobalState(t)
	t.Setenv("SMTP_FROM_NAME", "Timezone Mail")
	t.Setenv("SMTP_FROM_EMAIL", "no-reply@example.test")
	dir := t.TempDir()
	cfg, err := Load(filepath.Join(dir, "server.yml"))
	if err != nil {
		t.Fatalf("Load() with SMTP environment: %v", err)
	}
	if got := nestedString(cfg.Values, "server.notifications.email.from.name"); got != "Timezone Mail" {
		t.Errorf("SMTP from name = %q, want environment value", got)
	}
	if got := nestedString(cfg.Values, "server.notifications.email.from.email"); got != "no-reply@example.test" {
		t.Errorf("SMTP from email = %q, want environment value", got)
	}
}

func TestLoadCanonicalTopLevelConfiguration(t *testing.T) {
	resetGlobalState(t)
	for _, name := range []string{"DATABASE_URL", "DB_TYPE", "DATABASE_DRIVER", "CACHE_URL", "CACHE_TYPE"} {
		t.Setenv(name, "")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "server.yml")
	content := `server:
  database:
    driver: mysql
db:
  driver: postgres
cache:
  type: redis
log:
  level: warn
  access:
    type: json
notify:
  email:
    smtp_host: mail.example.test
    from_name: Timezones
contact:
  admin:
    webhooks_telegram: https://hooks.example.test/telegram
    webhooks_telegram_secret: hook-secret
proxy:
  client_ip_header: auto
limit:
  read:
    requests: 42
scheduler:
  backup_daily:
    enabled: false
update:
  branch: beta
`
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatalf("write canonical config: %v", err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load() canonical config: %v", err)
	}
	for _, test := range []struct {
		path string
		want string
	}{
		{"server.database.driver", "postgres"},
		{"server.cache.type", "redis"},
		{"server.logs.level", "warn"},
		{"server.logs.access.format", "json"},
		{"server.notifications.email.smtp.host", "mail.example.test"},
		{"server.notifications.email.from.name", "Timezones"},
		{"server.contact.admin.webhooks.telegram", "https://hooks.example.test/telegram"},
		{"server.contact.admin.webhooks.telegram_secret", "hook-secret"},
		{"server.trusted_proxies.client_ip_header", "auto"},
	} {
		if got := nestedString(cfg.Values, test.path); got != test.want {
			t.Errorf("%s = %q, want %q", test.path, got, test.want)
		}
	}
	if got, _ := valueAt(cfg.Values, "server.rate_limit.read.requests"); got != 42 {
		t.Errorf("server.rate_limit.read.requests = %v, want 42", got)
	}
	if got, _ := valueAt(cfg.Values, "server.scheduler.tasks.backup_daily.enabled"); got != false {
		t.Errorf("server.scheduler.tasks.backup_daily.enabled = %v, want false", got)
	}
	if got := nestedString(cfg.Values, "server.update.branch"); got != "beta" {
		t.Errorf("server.update.branch = %q, want beta", got)
	}
	if roundTrip := runtimeConfigValuesToCanonical(cfg.Values); nestedString(roundTrip, "update.branch") != "beta" {
		t.Errorf("canonical update.branch round trip = %q, want beta", nestedString(roundTrip, "update.branch"))
	}
}

func TestCanonicalConfigAdapterMapsMetricsAndSecretPaths(t *testing.T) {
	canonical := map[string]any{
		"server": map[string]any{"pid": false, "database": map[string]any{"driver": "mysql"}},
		"db":     map[string]any{"driver": "postgres"},
		"metrics": map[string]any{
			"prometheus": map[string]any{"token": "prometheus-token"},
			"loki": map[string]any{
				"url":      "https://logs.example.test/loki/api/v1/push",
				"token":    map[string]any{"push": "push-token", "pull": "pull-token"},
				"username": "loki-user", "password": "loki-password",
			},
		},
		"backup":  map[string]any{"encryption": map[string]any{"password": "backup-password"}},
		"restore": map[string]any{"max_files": 123},
		"notify":  map[string]any{"email": map[string]any{"smtp_password": "mail-password", "from_name": "Timezones"}},
		"contact": map[string]any{"admin": map[string]any{"webhooks_telegram": "https://hooks.example.test/telegram", "webhooks_telegram_secret": "hook-secret"}},
	}
	runtimeValues := canonicalConfigValuesToRuntime(canonical)
	for _, test := range []struct {
		path string
		want any
	}{
		{"server.pidfile", false},
		{"server.database.driver", "postgres"},
		{"server.metrics.auth.tokens.prometheus", "prometheus-token"},
		{"server.metrics.auth.tokens.loki", "pull-token"},
		{"server.logs.remote.loki.auth.bearer_token", "push-token"},
		{"server.logs.remote.loki.auth.username", "loki-user"},
		{"server.logs.remote.loki.auth.password", "loki-password"},
		{"server.backup.encryption_password", "backup-password"},
		{"server.restore.max_files", 123},
		{"server.notifications.email.smtp.password", "mail-password"},
		{"server.notifications.email.from.name", "Timezones"},
		{"server.contact.admin.webhooks.telegram", "https://hooks.example.test/telegram"},
		{"server.contact.admin.webhooks.telegram_secret", "hook-secret"},
	} {
		if got, _ := valueAt(runtimeValues, test.path); !reflect.DeepEqual(got, test.want) {
			t.Errorf("runtime %s = %#v, want %#v", test.path, got, test.want)
		}
	}
	roundTrip := runtimeConfigValuesToCanonical(runtimeValues)
	for _, test := range []struct {
		path string
		want any
	}{
		{"server.pid", false},
		{"metrics.prometheus.token", "prometheus-token"},
		{"metrics.loki.token.push", "push-token"},
		{"metrics.loki.token.pull", "pull-token"},
		{"metrics.loki.username", "loki-user"},
		{"metrics.loki.password", "loki-password"},
		{"backup.encryption.password", "backup-password"},
		{"restore.max_files", 123},
		{"notify.email.smtp_password", "mail-password"},
		{"notify.email.from_name", "Timezones"},
	} {
		if got, _ := valueAt(roundTrip, test.path); !reflect.DeepEqual(got, test.want) {
			t.Errorf("canonical %s = %#v, want %#v", test.path, got, test.want)
		}
	}
}

func TestCanonicalConfigMigrationPreservesCanonicalWinnerAndSecrets(t *testing.T) {
	dir := t.TempDir()
	configPath := filepath.Join(dir, "server.yml")
	original := []byte("# keep this comment\nserver:\n  database:\n    driver: mysql\n  token: old-token\ndb:\n  driver: postgres\nnotify:\n  email:\n    smtp_password: canonical-mail-secret\n")
	if err := os.WriteFile(configPath, original, 0600); err != nil {
		t.Fatal(err)
	}
	secretPath := filepath.Join(dir, "secrets.yml")
	if err := os.WriteFile(secretPath, []byte("db:\n  token: existing-db-token\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := migrateConfigLayout(configPath); err != nil {
		t.Fatalf("migrateConfigLayout() error: %v", err)
	}
	backup, err := os.ReadFile(configPath + ".bak")
	if err != nil || !reflect.DeepEqual(backup, original) {
		t.Fatalf("server backup = %q, %v; want original bytes", backup, err)
	}
	secretBackup, err := os.ReadFile(secretPath + ".bak")
	if err != nil || string(secretBackup) != "db:\n  token: existing-db-token\n" {
		t.Fatalf("secrets backup = %q, %v", secretBackup, err)
	}
	config, err := readConfigFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if got := nestedString(config.values, "db.driver"); got != "postgres" {
		t.Errorf("canonical db.driver = %q, want postgres", got)
	}
	if _, exists := valueAt(config.values, "server.database.driver"); exists {
		t.Error("legacy database driver remained after canonical value won")
	}
	secrets, err := readConfigFile(secretPath)
	if err != nil {
		t.Fatal(err)
	}
	if got := nestedString(secrets.values, "server.token"); got != "old-token" {
		t.Errorf("migrated server token = %q, want old-token", got)
	}
	if got := nestedString(secrets.values, "notify.email.smtp_password"); got != "canonical-mail-secret" {
		t.Errorf("migrated SMTP password = %q", got)
	}
	if got := nestedString(secrets.values, "db.token"); got != "existing-db-token" {
		t.Errorf("existing db token = %q, want existing-db-token", got)
	}
}

func TestDiagnosticSettingsUseCanonicalPaths(t *testing.T) {
	cfg := configFromValues(map[string]any{
		"server": map[string]any{
			"database": map[string]any{"driver": "postgres", "token": "sensitive"},
			"logs":     map[string]any{"level": "warn"},
		},
	}, nil, map[string]sourceInfo{
		"server.database.driver": {file: "server.yml", line: 4},
		"server.database.token":  {file: "secrets.yml", line: 2},
	})
	diagnostics := cfg.DiagnosticSettings()
	if got := diagnostics["db.driver"].Value; got != "postgres" {
		t.Errorf("canonical db.driver diagnostic = %#v", got)
	}
	if got := diagnostics["db.driver"].Source; got.Layer != "file" || got.Name != "server.yml" || got.Line != 4 {
		t.Errorf("canonical db.driver source = %#v", got)
	}
	if got := diagnostics["db.token"].Value; got != "********" {
		t.Errorf("canonical db.token diagnostic exposed value: %#v", got)
	}
}

func TestLegacyConfigurationFallbackWhenBackupIsReadOnly(t *testing.T) {
	resetGlobalState(t)
	dir := t.TempDir()
	configPath := filepath.Join(dir, "server.yml")
	original := []byte("server:\n  database:\n    driver: mysql\n")
	if err := os.WriteFile(configPath, original, 0600); err != nil {
		t.Fatal(err)
	}
	previousWriter := migrationBackupWriter
	migrationBackupWriter = func(string, []byte) error { return os.ErrPermission }
	t.Cleanup(func() { migrationBackupWriter = previousWriter })
	var logs bytes.Buffer
	previousOutput := log.Writer()
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(previousOutput) })
	cfg, err := Load(configPath)
	if err != nil {
		t.Fatalf("Load() with read-only migration target: %v", err)
	}
	if got := nestedString(cfg.Values, "server.database.driver"); got != "mysql" {
		t.Errorf("legacy fallback driver = %q, want mysql", got)
	}
	if count := strings.Count(logs.String(), "configuration migration skipped:"); count != 1 {
		t.Errorf("migration warning count = %d, want 1; log: %s", count, logs.String())
	}
	if data, err := os.ReadFile(configPath); err != nil || !reflect.DeepEqual(data, original) {
		t.Errorf("read-only source changed: data=%q err=%v", data, err)
	}
}

func TestDNSProviderAliasConflictDegradesConfigAndPreservesSource(t *testing.T) {
	resetGlobalState(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "server.yml")
	original := []byte("server:\n  ssl:\n    dns01:\n      provider: provider-a\n    letsencrypt:\n      provider: provider-b\n")
	if err := os.WriteFile(path, original, 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load() conflicting DNS aliases: %v", err)
	}
	if !reflect.DeepEqual(cfg.DegradedReasons, []string{"config_conflict"}) {
		t.Errorf("degraded reasons = %#v, want config_conflict", cfg.DegradedReasons)
	}
	if got := nestedString(cfg.Values, "server.ssl.letsencrypt.dns_provider"); got != "" {
		t.Errorf("conflicting aliases produced canonical provider %q", got)
	}
	if data, err := os.ReadFile(path); err != nil || !reflect.DeepEqual(data, original) {
		t.Errorf("conflicting source changed: data=%q err=%v", data, err)
	}
}

func TestDNSProviderAliasesSplitAcrossFilesConflict(t *testing.T) {
	resetGlobalState(t)
	dir := t.TempDir()
	configPath := filepath.Join(dir, "server.yml")
	dropDir := filepath.Join(dir, "server.d")
	if err := os.Mkdir(dropDir, 0700); err != nil {
		t.Fatal(err)
	}
	base := []byte("server:\n  ssl:\n    dns01:\n      provider: provider-a\n")
	dropIn := []byte("server:\n  ssl:\n    letsencrypt:\n      provider: provider-b\n")
	if err := os.WriteFile(configPath, base, 0600); err != nil {
		t.Fatal(err)
	}
	dropPath := filepath.Join(dropDir, "override.yml")
	if err := os.WriteFile(dropPath, dropIn, 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(configPath)
	if err != nil {
		t.Fatalf("Load() with split DNS aliases: %v", err)
	}
	if !reflect.DeepEqual(cfg.DegradedReasons, []string{"config_conflict"}) {
		t.Errorf("degraded reasons = %#v, want config_conflict", cfg.DegradedReasons)
	}
	if got := nestedString(cfg.Values, "server.ssl.letsencrypt.dns_provider"); got != "" {
		t.Errorf("conflicting aliases produced canonical provider %q", got)
	}
	if got := nestedString(cfg.Values, "server.ssl.dns01.provider"); got != "provider-a" {
		t.Errorf("base alias = %q, want provider-a", got)
	}
	if got := nestedString(cfg.Values, "server.ssl.letsencrypt.provider"); got != "provider-b" {
		t.Errorf("drop-in alias = %q, want provider-b", got)
	}
	for path, want := range map[string][]byte{configPath: base, configPath + ".bak": base, dropPath: dropIn, dropPath + ".bak": dropIn} {
		data, err := os.ReadFile(path)
		if err != nil || !reflect.DeepEqual(data, want) {
			t.Errorf("preserved DNS alias file %s = %q, %v", path, data, err)
		}
	}
}

func TestEqualDNSProviderAliasesSplitAcrossFilesMigrate(t *testing.T) {
	resetGlobalState(t)
	dir := t.TempDir()
	configPath := filepath.Join(dir, "server.yml")
	dropDir := filepath.Join(dir, "server.d")
	if err := os.Mkdir(dropDir, 0700); err != nil {
		t.Fatal(err)
	}
	base := []byte("server:\n  ssl:\n    dns01:\n      provider: cloudflare\n")
	dropPath := filepath.Join(dropDir, "override.yml")
	dropIn := []byte("server:\n  ssl:\n    letsencrypt:\n      provider: cloudflare\n")
	if err := os.WriteFile(configPath, base, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dropPath, dropIn, 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(configPath)
	if err != nil {
		t.Fatalf("Load() with equal split DNS aliases: %v", err)
	}
	if len(cfg.DegradedReasons) != 0 {
		t.Errorf("degraded reasons = %#v, want none", cfg.DegradedReasons)
	}
	if got := nestedString(cfg.Values, "server.ssl.letsencrypt.dns_provider"); got != "cloudflare" {
		t.Errorf("migrated DNS provider = %q, want cloudflare", got)
	}
	for _, path := range []string{configPath, dropPath} {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(data), "provider:") && !strings.Contains(string(data), "dns_provider:") {
			t.Errorf("provider alias remains in %s: %s", path, data)
		}
	}
}

func TestCanonicalDNSProviderWinsOverLegacyDropInAlias(t *testing.T) {
	resetGlobalState(t)
	dir := t.TempDir()
	configPath := filepath.Join(dir, "server.yml")
	dropDir := filepath.Join(dir, "server.d")
	if err := os.Mkdir(dropDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(configPath, []byte("ssl:\n  letsencrypt:\n    dns_provider: canonical-provider\n"), 0600); err != nil {
		t.Fatal(err)
	}
	dropPath := filepath.Join(dropDir, "override.yml")
	if err := os.WriteFile(dropPath, []byte("server:\n  ssl:\n    letsencrypt:\n      provider: legacy-provider\n"), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(configPath)
	if err != nil {
		t.Fatalf("Load() with canonical DNS provider and legacy alias: %v", err)
	}
	if got := nestedString(cfg.Values, "server.ssl.letsencrypt.dns_provider"); got != "canonical-provider" {
		t.Errorf("DNS provider = %q, want canonical-provider", got)
	}
	if len(cfg.DegradedReasons) != 0 {
		t.Errorf("degraded reasons = %#v, want none", cfg.DegradedReasons)
	}
	data, err := os.ReadFile(dropPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "provider: legacy-provider") {
		t.Errorf("legacy provider alias was not removed: %s", data)
	}
}

func TestLegacyEncryptedDNSCredentialsMigration(t *testing.T) {
	key := bytes.Repeat([]byte{17}, 32)
	keyText := base64.RawStdEncoding.EncodeToString(key)
	ciphertext, err := encryptCredential(key, `{"DNS_API_TOKEN":"legacy-token","DNS_ZONE":"example.test"}`)
	if err != nil {
		t.Fatal(err)
	}
	values := map[string]any{}
	setValue(values, "server.security.encryption_key", keyText)
	setValue(values, "server.ssl.letsencrypt.dns_provider", "cloudflare")
	setValue(values, "server.ssl.letsencrypt.credentials_encrypted", "enc:v1:"+ciphertext)
	if err := migrateLegacyDNSCredentials(values); err != nil {
		t.Fatalf("migrateLegacyDNSCredentials() error: %v", err)
	}
	if got := nestedString(values, "server.ssl.letsencrypt.dns_credentials.DNS_API_TOKEN"); got != "legacy-token" {
		t.Errorf("migrated DNS token = %q", got)
	}
	if got := nestedString(values, "server.ssl.letsencrypt.dns_credentials.DNS_ZONE"); got != "example.test" {
		t.Errorf("migrated DNS zone = %q", got)
	}
	if _, exists := valueAt(values, "server.ssl.letsencrypt.credentials_encrypted"); exists {
		t.Error("encrypted legacy DNS value remained after success")
	}
}

func TestLegacyEncryptedDNSCredentialFailuresPreserveValues(t *testing.T) {
	key := bytes.Repeat([]byte{23}, 32)
	keyText := base64.RawStdEncoding.EncodeToString(key)
	validJSON, err := encryptCredential(key, `{"DNS_TOKEN":"value"}`)
	if err != nil {
		t.Fatal(err)
	}
	badJSON, err := encryptCredential(key, `{"DNS_TOKEN":`)
	if err != nil {
		t.Fatal(err)
	}
	otherKey := bytes.Repeat([]byte{24}, 32)
	wrongKeyCipher, err := encryptCredential(otherKey, `{"DNS_TOKEN":"value"}`)
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name      string
		provider  string
		cipher    string
		collision bool
	}{
		{name: "provider missing", cipher: "enc:v1:" + validJSON},
		{name: "provider invalid", provider: "../cloudflare", cipher: "enc:v1:" + validJSON},
		{name: "decryption failed", provider: "cloudflare", cipher: "enc:v1:" + wrongKeyCipher},
		{name: "invalid JSON", provider: "cloudflare", cipher: "enc:v1:" + badJSON},
		{name: "credential collision", provider: "cloudflare", cipher: "enc:v1:" + validJSON, collision: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			values := map[string]any{}
			setValue(values, "server.security.encryption_key", keyText)
			if test.provider != "" {
				setValue(values, "server.ssl.letsencrypt.dns_provider", test.provider)
			}
			setValue(values, "server.ssl.letsencrypt.credentials_encrypted", test.cipher)
			if test.collision {
				setValue(values, "server.ssl.letsencrypt.dns_credentials.DNS_TOKEN", "canonical")
			}
			before := cloneMap(values)
			if err := migrateLegacyDNSCredentials(values); err == nil {
				t.Fatal("migrateLegacyDNSCredentials() unexpectedly succeeded")
			}
			if !reflect.DeepEqual(values, before) {
				t.Errorf("failed migration changed values: got %#v, want %#v", values, before)
			}
		})
	}
}

func TestLegacyEncryptedDNSMigrationKeepsCanonicalProvider(t *testing.T) {
	key := bytes.Repeat([]byte{31}, 32)
	keyText := base64.RawStdEncoding.EncodeToString(key)
	ciphertext, err := encryptCredential(key, `{"DNS_TOKEN":"legacy"}`)
	if err != nil {
		t.Fatal(err)
	}
	values := map[string]any{}
	setValue(values, "server.security.encryption_key", keyText)
	setValue(values, "server.ssl.letsencrypt.dns_provider", "canonical-provider")
	setValue(values, "server.ssl.dns01.provider", "legacy-provider")
	setValue(values, "server.ssl.dns01.credentials_encrypted", "enc:v1:"+ciphertext)
	migrated := migrateLegacyValues(values)
	if got := nestedString(migrated, "server.ssl.letsencrypt.dns_provider"); got != "canonical-provider" {
		t.Errorf("DNS provider = %q, want canonical-provider", got)
	}
	if got := nestedString(migrated, "server.ssl.letsencrypt.dns_credentials.DNS_TOKEN"); got != "legacy" {
		t.Errorf("DNS credential = %q, want legacy", got)
	}
}

func TestFailedLegacyDNSCredentialMigrationPreservesBackupAndDegradesConfig(t *testing.T) {
	resetGlobalState(t)
	key := bytes.Repeat([]byte{41}, 32)
	ciphertext, err := encryptCredential(key, `{"DNS_TOKEN":"legacy"}`)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "server.yml")
	original := []byte("security:\n  encryption_key: " + base64.RawStdEncoding.EncodeToString(key) + "\nssl:\n  letsencrypt:\n    credentials_encrypted: enc:v1:" + ciphertext + "\n")
	if err := os.WriteFile(path, original, 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load() with invalid legacy DNS migration: %v", err)
	}
	if !reflect.DeepEqual(cfg.DegradedReasons, []string{"config_migration_failed"}) {
		t.Errorf("degraded reasons = %#v, want config_migration_failed", cfg.DegradedReasons)
	}
	for _, backupPath := range []string{path, path + ".bak"} {
		data, err := os.ReadFile(backupPath)
		if err != nil || !reflect.DeepEqual(data, original) {
			t.Errorf("preserved file %s = %q, %v; want original bytes", backupPath, data, err)
		}
	}
}

func TestSharedWebhookSecretWithoutDeclaredReceiverIsRemovedAndMasked(t *testing.T) {
	resetGlobalState(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "server.yml")
	original := []byte("server:\n  security:\n    webhook_secret: obsolete-secret-value\n")
	if err := os.WriteFile(path, original, 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load() obsolete shared webhook secret: %v", err)
	}
	if _, exists := valueAt(cfg.Values, "server.security.webhook_secret"); exists {
		t.Error("obsolete shared webhook secret remained in runtime configuration")
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "webhook_secret") || strings.Contains(string(data), "obsolete-secret-value") {
		t.Errorf("obsolete webhook secret remained in source: %s", data)
	}
	backup, err := os.ReadFile(path + ".bak")
	if err != nil || !reflect.DeepEqual(backup, original) {
		t.Errorf("webhook secret backup = %q, %v", backup, err)
	}
	diagnostic := configFromValues(map[string]any{"server": map[string]any{"security": map[string]any{"webhook_secret": "obsolete-secret-value"}}}, nil)
	if got := diagnostic.DiagnosticSettings()["security.webhook_secret"].Value; got != "********" {
		t.Errorf("webhook secret diagnostic = %#v, want masked", got)
	}
}

func TestLegacyDNSMigrationWritesOnlyEncryptedSecretsAndReloadsRuntimeValue(t *testing.T) {
	resetGlobalState(t)
	key := bytes.Repeat([]byte{51}, 32)
	keyText := base64.RawStdEncoding.EncodeToString(key)
	ciphertext, err := encryptCredential(key, `{"DNS_API_TOKEN":"never-write-this-plaintext"}`)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "server.yml")
	original := []byte("server:\n  ssl:\n    letsencrypt:\n      provider: cloudflare\n      credentials_encrypted: enc:v1:" + ciphertext + "\n")
	if err := os.WriteFile(path, original, 0600); err != nil {
		t.Fatal(err)
	}
	secretPath := filepath.Join(dir, "secrets.yml")
	if err := os.WriteFile(secretPath, []byte("security:\n  encryption_key: "+keyText+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load() legacy DNS credentials: %v", err)
	}
	if got := nestedString(cfg.Values, "server.ssl.letsencrypt.dns_credentials.DNS_API_TOKEN"); got != "never-write-this-plaintext" {
		t.Errorf("runtime DNS credential = %q", got)
	}
	secretData, err := os.ReadFile(secretPath)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(secretData), "never-write-this-plaintext") || !strings.Contains(string(secretData), "enc:v1:") {
		t.Errorf("secrets.yml contains plaintext or lacks ciphertext: %s", secretData)
	}
	secretFile, err := readConfigFile(secretPath)
	if err != nil {
		t.Fatal(err)
	}
	stored := nestedString(secretFile.values, "ssl.letsencrypt.dns_credentials.DNS_API_TOKEN")
	if !strings.HasPrefix(stored, "enc:v1:") {
		t.Errorf("stored DNS credential = %q, want enc:v1 ciphertext", stored)
	}
	if strings.Contains(string(secretData), "credentials_encrypted:") {
		t.Errorf("whole-object encrypted legacy value remained in secrets.yml: %s", secretData)
	}
}

func TestLoadReportsInvalidTokenAndUnreadableSecrets(t *testing.T) {
	resetGlobalState(t)
	dir := t.TempDir()
	configPath := filepath.Join(dir, "server.yml")
	if err := os.WriteFile(configPath, []byte("server:\n  token: malformed-token\n"), 0600); err != nil {
		t.Fatal(err)
	}
	secretPath := filepath.Join(dir, "secrets.yml")
	malformed := []byte("not: [valid: yaml\n")
	if err := os.WriteFile(secretPath, malformed, 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(configPath)
	if err != nil {
		t.Fatalf("Load() with invalid token and secrets: %v", err)
	}
	if !reflect.DeepEqual(cfg.DegradedReasons, []string{"secrets_unreadable", "server_token_invalid"}) {
		t.Errorf("degraded reasons = %#v, want invalid token and unreadable secrets once each", cfg.DegradedReasons)
	}
	if got := nestedString(cfg.Values, "server.token"); got != "malformed-token" {
		t.Errorf("invalid token = %q, want preserved malformed token", got)
	}
	if data, err := os.ReadFile(secretPath); err != nil || !bytes.Equal(data, malformed) {
		t.Errorf("unparseable secrets were changed: %q, %v", data, err)
	}
}

func TestLegacyDNSMigrationRejectsSplitLayerCanonicalCollision(t *testing.T) {
	resetGlobalState(t)
	key := bytes.Repeat([]byte{63}, 32)
	ciphertext, err := encryptCredential(key, `{"DNS_TOKEN":"legacy-value"}`)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	configPath := filepath.Join(dir, "server.yml")
	original := []byte("server:\n  ssl:\n    letsencrypt:\n      provider: cloudflare\n      credentials_encrypted: enc:v1:" + ciphertext + "\n")
	if err := os.WriteFile(configPath, original, 0600); err != nil {
		t.Fatal(err)
	}
	secretPath := filepath.Join(dir, "secrets.yml")
	secrets := "security:\n  encryption_key: " + base64.RawStdEncoding.EncodeToString(key) + "\nssl:\n  letsencrypt:\n    dns_credentials:\n      DNS_TOKEN: canonical-value\n"
	if err := os.WriteFile(secretPath, []byte(secrets), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(configPath)
	if err != nil {
		t.Fatalf("Load() with split DNS credential collision: %v", err)
	}
	if !reflect.DeepEqual(cfg.DegradedReasons, []string{"config_migration_failed"}) {
		t.Errorf("degraded reasons = %#v, want config_migration_failed", cfg.DegradedReasons)
	}
	if got := nestedString(cfg.Values, "server.ssl.letsencrypt.dns_credentials.DNS_TOKEN"); got != "canonical-value" {
		t.Errorf("canonical DNS credential = %q, want canonical-value", got)
	}
	data, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(data, []byte("credentials_encrypted:")) {
		t.Errorf("conflicting legacy DNS source was migrated: %s", data)
	}
	backup, err := os.ReadFile(configPath + ".bak")
	if err != nil || !bytes.Equal(backup, original) {
		t.Errorf("conflicting legacy DNS backup = %q, %v", backup, err)
	}
}

// TestLoad covers: file doesn't exist (creates default + returns it), file
// exists with partial YAML (merges over defaults), and malformed YAML
// (is ignored so startup continues).
func TestLoad(t *testing.T) {
	t.Run("creates default when missing", func(t *testing.T) {
		resetGlobalState(t)
		dir := t.TempDir()
		path := filepath.Join(dir, "server.yml")

		cfg, err := Load(path)
		if err != nil {
			t.Fatalf("Load() unexpected error: %v", err)
		}
		if cfg.Server.Address != "[::]" {
			t.Errorf("Load() returned Server.Address = %q, want default", cfg.Server.Address)
		}
		if _, err := os.Stat(path); err != nil {
			t.Errorf("Load() did not create config file: %v", err)
		}
		generated, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("read generated config: %v", err)
		}
		if !strings.Contains(string(generated), "output:\n    color: true\n    emoji: true") {
			t.Errorf("generated config does not document terminal output defaults: %s", generated)
		}
	})

	t.Run("loads existing partial YAML over defaults", func(t *testing.T) {
		resetGlobalState(t)
		dir := t.TempDir()
		path := filepath.Join(dir, "server.yml")
		partial := "server:\n  port: \"9999\"\n  address: \"127.0.0.1\"\n"
		if err := os.WriteFile(path, []byte(partial), 0644); err != nil {
			t.Fatalf("failed to write fixture config: %v", err)
		}

		cfg, err := Load(path)
		if err != nil {
			t.Fatalf("Load() unexpected error: %v", err)
		}
		if cfg.Server.Port != "9999" {
			t.Errorf("Server.Port = %q, want %q", cfg.Server.Port, "9999")
		}
		if cfg.Server.Address != "127.0.0.1" {
			t.Errorf("Server.Address = %q, want %q", cfg.Server.Address, "127.0.0.1")
		}
		// Fields absent from the partial YAML must still carry defaults.
		if cfg.Server.Mode != "production" {
			t.Errorf("Server.Mode = %q, want default %q", cfg.Server.Mode, "production")
		}
	})

	t.Run("malformed YAML is ignored", func(t *testing.T) {
		resetGlobalState(t)
		dir := t.TempDir()
		path := filepath.Join(dir, "server.yml")
		if err := os.WriteFile(path, []byte("server: [this is not valid: yaml"), 0644); err != nil {
			t.Fatalf("failed to write fixture config: %v", err)
		}

		cfg, err := Load(path)
		if err != nil {
			t.Fatalf("Load() unexpected error for malformed YAML: %v", err)
		}
		if cfg.Server.Mode != "production" {
			t.Fatalf("malformed configuration changed defaults: mode=%q", cfg.Server.Mode)
		}
	})
}

func TestSymlinkedDropInIsReadOnlyAndLoaded(t *testing.T) {
	resetGlobalState(t)
	root := t.TempDir()
	configDir := filepath.Join(root, "config")
	if err := os.MkdirAll(filepath.Join(configDir, "server.d"), 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(configDir, "server.yml")
	if err := os.WriteFile(path, []byte("server:\n  port: '8080'\n"), 0600); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(root, "external.yml")
	if err := os.WriteFile(target, []byte("server:\n  port: '8081'\n"), 0644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(configDir, "server.d", "20-external.yml")
	if err := os.Symlink(target, link); err != nil {
		t.Skipf("symlink creation unavailable: %v", err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load() with symlinked drop-in: %v", err)
	}
	if cfg.Server.Port != "8081" {
		t.Fatalf("effective port = %q, want symlinked drop-in value", cfg.Server.Port)
	}
	cfg.Server.Port = "8082"
	if err := Save(); err == nil || !strings.Contains(err.Error(), "read-only symlink") {
		t.Fatalf("Save() error = %v, want read-only symlink error", err)
	}
	contents, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	if string(contents) != "server:\n  port: '8081'\n" {
		t.Fatalf("external drop-in was modified: %s", contents)
	}
}

// TestGet covers the nil-current fallback and the loaded-current passthrough.
func TestGet(t *testing.T) {
	t.Run("nil current returns default", func(t *testing.T) {
		resetGlobalState(t)
		cfg := Get()
		if cfg.Server.Address != "[::]" {
			t.Errorf("Get() with no current = %+v, want default", cfg)
		}
	})

	t.Run("returns loaded current", func(t *testing.T) {
		resetGlobalState(t)
		dir := t.TempDir()
		path := filepath.Join(dir, "server.yml")
		if _, err := Load(path); err != nil {
			t.Fatalf("Load() unexpected error: %v", err)
		}

		cfg := Get()
		if cfg == nil {
			t.Fatal("Get() returned nil after Load()")
		}
	})
}

// TestSave covers the no-config-loaded error path and verifies that generated
// listener settings are written without replacing unrelated configuration.
func TestSave(t *testing.T) {
	t.Run("no config loaded returns error", func(t *testing.T) {
		resetGlobalState(t)
		if err := Save(); err == nil {
			t.Fatal("Save() expected error when no config loaded, got nil")
		}
	})

	t.Run("writes file and round-trips serialized fields", func(t *testing.T) {
		resetGlobalState(t)
		dir := t.TempDir()
		path := filepath.Join(dir, "server.yml")

		cfg, err := Load(path)
		if err != nil {
			t.Fatalf("Load() unexpected error: %v", err)
		}
		cfg.Server.Port = "1234"
		cfg.Server.FQDN = "example.com"
		cfg.WebUI.Theme = "light"

		if err := Save(); err != nil {
			t.Fatalf("Save() unexpected error: %v", err)
		}

		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("failed to read saved config: %v", err)
		}
		content := string(data)
		if !contains(content, `port: "1234"`) {
			t.Errorf("saved config missing port: %s", content)
		}
		if !contains(content, `fqdn: ""`) || contains(content, "example.com") {
			t.Errorf("Save() changed a setting outside the port key: %s", content)
		}
		if !contains(content, "# Base configuration.") {
			t.Errorf("saved config lost its creation header: %s", content)
		}
	})

	t.Run("updates the supplying drop-in and preserves comments", func(t *testing.T) {
		resetGlobalState(t)
		dir := t.TempDir()
		path := filepath.Join(dir, "server.yml")
		if err := os.WriteFile(path, []byte("server:\n  port: '8080'\n  address: '[::]'\n"), 0600); err != nil {
			t.Fatal(err)
		}
		dropDir := filepath.Join(dir, "server.d")
		if err := os.Mkdir(dropDir, 0700); err != nil {
			t.Fatal(err)
		}
		dropIn := filepath.Join(dropDir, "20-listener.yml")
		if err := os.WriteFile(dropIn, []byte("# operator listener\nserver:\n  port: '8081' # active\n"), 0600); err != nil {
			t.Fatal(err)
		}
		cfg, err := Load(path)
		if err != nil {
			t.Fatal(err)
		}
		cfg.Server.Port = "1234"
		if err := Save(); err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(dropIn)
		if err != nil {
			t.Fatal(err)
		}
		if !contains(string(data), "# operator listener") || !contains(string(data), "# active") || !contains(string(data), `port: "1234"`) {
			t.Fatalf("drop-in comments or updated value missing: %s", data)
		}
		base, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if contains(string(base), `port: "1234"`) {
			t.Fatalf("base file was edited instead of the supplying drop-in: %s", base)
		}
	})
}

func contains(haystack, needle string) bool {
	return len(haystack) >= len(needle) && (func() bool {
		for i := 0; i+len(needle) <= len(haystack); i++ {
			if haystack[i:i+len(needle)] == needle {
				return true
			}
		}
		return false
	})()
}

// TestGetTheme verifies the passthrough to WebUI.Theme.
func TestGetTheme(t *testing.T) {
	resetGlobalState(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "server.yml")
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load() unexpected error: %v", err)
	}
	cfg.WebUI.Theme = "custom"

	if got := GetTheme(); got != "custom" {
		t.Errorf("GetTheme() = %q, want %q", got, "custom")
	}
}

// TestGetCORS covers the empty-CORS fallback to "*" and the explicit
// passthrough case.
func TestGetCORS(t *testing.T) {
	t.Run("empty falls back to wildcard", func(t *testing.T) {
		resetGlobalState(t)
		dir := t.TempDir()
		path := filepath.Join(dir, "server.yml")
		cfg, err := Load(path)
		if err != nil {
			t.Fatalf("Load() unexpected error: %v", err)
		}
		cfg.WebSecurity.CORS = ""

		if got := GetCORS(); got != "*" {
			t.Errorf("GetCORS() = %q, want %q", got, "*")
		}
	})

	t.Run("explicit value passes through", func(t *testing.T) {
		resetGlobalState(t)
		dir := t.TempDir()
		path := filepath.Join(dir, "server.yml")
		cfg, err := Load(path)
		if err != nil {
			t.Fatalf("Load() unexpected error: %v", err)
		}
		cfg.WebSecurity.CORS = "https://example.com"

		if got := GetCORS(); got != "https://example.com" {
			t.Errorf("GetCORS() = %q, want %q", got, "https://example.com")
		}
	})
}

func TestMergedConfigurationLayers(t *testing.T) {
	resetGlobalState(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "server.yml")
	if err := os.WriteFile(path, []byte("server:\n  mode: development\n  address: 127.0.0.1\n"), 0600); err != nil {
		t.Fatal(err)
	}
	dropInDir := filepath.Join(dir, "server.d")
	if err := os.MkdirAll(dropInDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dropInDir, "10-mode.yaml"), []byte("server:\n  mode: debug\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dropInDir, "20-reset.yml"), []byte("server:\n  mode: null\n"), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Server.Mode != "debug" {
		t.Fatalf("null did not fall through to the lower layer: mode=%q", cfg.Server.Mode)
	}
	if len(cfg.Sources) != 4 || cfg.Sources[3] != filepath.Join(dir, "secrets.yml") {
		t.Fatalf("loaded sources=%v, want server.yml, two drop-ins and generated secrets.yml", cfg.Sources)
	}
}

func TestEnvironmentOverrideRecordsSourceAndSkipsShadowedValidation(t *testing.T) {
	resetGlobalState(t)
	t.Setenv("MODE", "debug")
	dir := t.TempDir()
	path := filepath.Join(dir, "server.yml")
	if err := os.WriteFile(path, []byte("server:\n  mode: invalid-mode\n"), 0600); err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	previousOutput := log.Writer()
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(previousOutput) })
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Server.Mode != "debug" {
		t.Fatalf("mode = %q, want MODE override", cfg.Server.Mode)
	}
	if got := cfg.ValueSources["server.mode"]; got.Layer != "environment" || got.Name != "MODE" {
		t.Errorf("mode source = %#v, want environment MODE", got)
	}
	if strings.Contains(logs.String(), "invalid configuration value in "+path) && strings.Contains(logs.String(), "key server.mode") {
		t.Errorf("shadowed file value was validated: %s", logs.String())
	}
}

func TestRuntimeOverrideAndDiagnosticSettingsMaskSecrets(t *testing.T) {
	cfg := DefaultConfig()
	setValue(cfg.Values, "server.token", "adm_sensitive-value")
	setValue(cfg.Values, "server.database.url", "libsql://user:password@example.test/db")
	cfg = ApplyRuntimeOverride(cfg, "server.mode", "debug", ValueSource{Layer: "flag", Name: "--mode"})
	settings := cfg.DiagnosticSettings()
	if got := settings["server.mode"].Source; got.Layer != "flag" || got.Name != "--mode" {
		t.Errorf("mode source = %#v, want --mode flag", got)
	}
	for _, key := range []string{"server.token", "db.url"} {
		if got := settings[key].Value; got != "********" {
			t.Errorf("diagnostic value %s = %#v, want masked", key, got)
		}
	}
}

func TestInvalidHigherLayersFallBackToValidLowerLayer(t *testing.T) {
	resetGlobalState(t)
	dir := t.TempDir()
	base := filepath.Join(dir, "server.yml")
	if err := os.WriteFile(base, []byte("server:\n  mode: debug\n"), 0600); err != nil {
		t.Fatal(err)
	}
	dropInDir := filepath.Join(dir, "server.d")
	if err := os.Mkdir(dropInDir, 0700); err != nil {
		t.Fatal(err)
	}
	for name, value := range map[string]string{"10-invalid.yml": "not-a-mode", "20-invalid.yml": "also-invalid"} {
		content := "server:\n  mode: " + value + "\n"
		if err := os.WriteFile(filepath.Join(dropInDir, name), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	cfg, err := Load(base)
	if err != nil {
		t.Fatalf("Load() returned error: %v", err)
	}
	if cfg.Server.Mode != "debug" {
		t.Fatalf("invalid overrides produced mode %q, want lower valid value debug", cfg.Server.Mode)
	}
}

func TestEmptyValuesFallThroughUnlessTheirDefinitionAssignsMeaning(t *testing.T) {
	defaults := defaultValues()
	base := map[string]any{"server": map[string]any{
		"mode":   "debug",
		"port":   "8080",
		"seo":    map[string]any{"canonical": "https://example.org"},
		"geoip":  map[string]any{"allow_countries": []any{"US"}},
		"update": map[string]any{"cli_min_version": "1.2.3"},
		"logs":   map[string]any{"audit": map[string]any{"group": "wheel"}},
		"tor":    map[string]any{"binary": "/usr/bin/tor"},
	}}
	overlay := map[string]any{"server": map[string]any{
		"mode":   "",
		"port":   "",
		"seo":    map[string]any{"canonical": ""},
		"geoip":  map[string]any{"allow_countries": []any{}},
		"update": map[string]any{"cli_min_version": ""},
		"logs":   map[string]any{"audit": map[string]any{"group": ""}},
		"tor":    map[string]any{"binary": ""},
	}}
	origins := map[string]sourceInfo{}
	values := mergeValues(defaults, base, defaults, "", origins, nil, "server.yml")
	values = mergeValues(values, overlay, defaults, "", origins, nil, "server.d/20-empty.yml")
	if got := nestedString(values, "server.mode"); got != "debug" {
		t.Fatalf("empty mode = %q, want lower layer debug", got)
	}
	if got := nestedString(values, "server.seo.canonical"); got != "" {
		t.Fatalf("empty canonical URL = %q, want explicit empty value", got)
	}
	if got := nestedString(values, "server.port"); got != "" {
		t.Fatalf("empty port = %q, want explicit empty value", got)
	}
	if got := nestedString(values, "server.update.cli_min_version"); got != "" {
		t.Fatalf("empty CLI minimum = %q, want explicit empty value", got)
	}
	if got := nestedString(values, "server.logs.audit.group"); got != "" {
		t.Fatalf("empty audit group = %q, want explicit empty value", got)
	}
	if got := nestedString(values, "server.tor.binary"); got != "" {
		t.Fatalf("empty Tor binary = %q, want explicit empty value", got)
	}
	if got := stringSliceAt(values, "server.geoip.allow_countries"); len(got) != 0 {
		t.Fatalf("empty GeoIP allow list = %v, want an explicit empty list", got)
	}
}

func TestNullInsideListResetsContainingSetting(t *testing.T) {
	defaults := defaultValues()
	base := cloneMap(defaults)
	basePath := "web.robots.allow"
	lines := map[string]int{basePath: 4}
	origins := map[string]sourceInfo{}
	overlay := map[string]any{"web": map[string]any{"robots": map[string]any{"allow": []any{"/public", nil}}}}
	merged := mergeValues(base, overlay, defaults, "", origins, lines, "server.d/web.yml")
	got := stringSliceAt(merged, basePath)
	want := stringSliceAt(defaults, basePath)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("null list entry left value %v, want default %v", got, want)
	}
}

func TestEnvironmentReferenceAndPrivateModes(t *testing.T) {
	resetGlobalState(t)
	t.Setenv("TIMEZONES_TEST_FQDN", "config.example")
	dir := t.TempDir()
	path := filepath.Join(dir, "server.yml")
	if err := os.WriteFile(path, []byte("server:\n  fqdn: ${TIMEZONES_TEST_FQDN}\n"), 0644); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Server.FQDN != "config.example" {
		t.Fatalf("fqdn=%q, want environment substitution", cfg.Server.FQDN)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0600 {
		t.Fatalf("server.yml mode=%#o, want 0600", info.Mode().Perm())
	}
	if _, err := os.Stat(filepath.Join(dir, "server.d")); !os.IsNotExist(err) {
		t.Fatalf("Load() created optional server.d: stat error = %v", err)
	}
}

func TestParseBoolValues(t *testing.T) {
	for _, test := range []struct {
		value string
		want  bool
	}{
		{"YES", true}, {"ok", true}, {"grant", true}, {"Nope", false}, {"deny", false},
	} {
		got, err := ParseBool(test.value, !test.want)
		if err != nil || got != test.want {
			t.Errorf("ParseBool(%q)=(%v,%v), want %v", test.value, got, err, test.want)
		}
	}
	if _, err := ParseBool("maybe", false); err == nil || !strings.Contains(err.Error(), "invalid boolean") {
		t.Fatalf("ParseBool(maybe) error=%v, want invalid boolean", err)
	}
}

func TestInvalidNestedBooleanUsesDefault(t *testing.T) {
	defaults := map[string]any{"server": map[string]any{"ssl": map[string]any{"enabled": false}}}
	values := map[string]any{"server": map[string]any{"ssl": map[string]any{"enabled": "maybe"}}}

	validateTypes(values, defaults, map[string]sourceInfo{"server.ssl.enabled": {file: "server.yml", line: 1}}, "")
	value, exists := valueAt(values, "server.ssl.enabled")
	got, ok := value.(bool)
	if !exists || !ok || got {
		t.Fatalf("server.ssl.enabled=%v, want default false", value)
	}
}

// TestFormatStringSlice covers the empty-slice and populated-slice branches.
func TestFormatStringSlice(t *testing.T) {
	tests := []struct {
		name  string
		input []string
		want  string
	}{
		{name: "empty", input: []string{}, want: "[]"},
		{name: "nil", input: nil, want: "[]"},
		{name: "single", input: []string{"a"}, want: `["a"]`},
		{name: "multiple", input: []string{"a", "b"}, want: `["a", "b"]`},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := formatStringSlice(tt.input); got != tt.want {
				t.Errorf("formatStringSlice(%v) = %q, want %q", tt.input, got, tt.want)
			}
		})
	}
}

// TestMigrateYamlToYml covers: no .yml suffix (no-op), .yml already exists
// (no-op), .yaml sibling exists and gets renamed, and neither exists (no-op).
func TestMigrateYamlToYml(t *testing.T) {
	t.Run("non-.yml path is a no-op", func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, "server.yaml")
		if err := migrateYamlToYml(path); err != nil {
			t.Fatalf("migrateYamlToYml() unexpected error: %v", err)
		}
	})

	t.Run(".yml already exists is a no-op", func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, "server.yml")
		if err := os.WriteFile(path, []byte("existing"), 0644); err != nil {
			t.Fatalf("failed to write fixture: %v", err)
		}
		yamlPath := filepath.Join(dir, "server.yaml")
		if err := os.WriteFile(yamlPath, []byte("old"), 0644); err != nil {
			t.Fatalf("failed to write fixture: %v", err)
		}

		if err := migrateYamlToYml(path); err != nil {
			t.Fatalf("migrateYamlToYml() unexpected error: %v", err)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("failed to read %s: %v", path, err)
		}
		if string(data) != "existing" {
			t.Errorf(".yml content = %q, want unchanged %q", data, "existing")
		}
	})

	t.Run(".yaml sibling is renamed to .yml", func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, "server.yml")
		yamlPath := filepath.Join(dir, "server.yaml")
		if err := os.WriteFile(yamlPath, []byte("migrated content"), 0644); err != nil {
			t.Fatalf("failed to write fixture: %v", err)
		}

		if err := migrateYamlToYml(path); err != nil {
			t.Fatalf("migrateYamlToYml() unexpected error: %v", err)
		}
		if _, err := os.Stat(yamlPath); !os.IsNotExist(err) {
			t.Error(".yaml file should no longer exist after migration")
		}
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("failed to read migrated .yml: %v", err)
		}
		if string(data) != "migrated content" {
			t.Errorf(".yml content = %q, want %q", data, "migrated content")
		}
	})

	t.Run("neither exists is a no-op", func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, "server.yml")
		if err := migrateYamlToYml(path); err != nil {
			t.Fatalf("migrateYamlToYml() unexpected error: %v", err)
		}
	})
}

func TestSchedulerMigrationRemovesUnsupportedTaskFields(t *testing.T) {
	values := map[string]any{"server": map[string]any{"scheduler": map[string]any{"tasks": map[string]any{
		"ssl_renewal": map[string]any{"enabled": false, "schedule": "0 3 * * *", "timeout": "2h", "renew_before": "7d"},
		"legacy":      "weekly",
	}}}}

	migrated := migrateLegacyValues(values)
	tasks := mapAt(migrated, "server.scheduler.tasks")
	if _, exists := tasks["legacy"]; exists {
		t.Fatal("bare-string scheduler task should be removed")
	}
	sslRenewal, ok := tasks["ssl_renewal"].(map[string]any)
	if !ok {
		t.Fatal("ssl_renewal task should remain a mapping")
	}
	if _, exists := sslRenewal["renew_before"]; exists {
		t.Fatal("unsupported scheduler task key should be removed")
	}
	if got := sslRenewal["timeout"]; got != "2h" {
		t.Errorf("scheduler task timeout = %v, want retained value %q", got, "2h")
	}
}

func TestSchedulerTaskTimeoutDefaultsAndValidation(t *testing.T) {
	defaults := defaultValues()
	tasks := mapAt(defaults, "server.scheduler.tasks")
	if got := nestedString(defaults, "server.scheduler.timezone"); got != "America/New_York" {
		t.Errorf("scheduler timezone = %q, want America/New_York", got)
	}
	if got := nestedString(defaults, "server.scheduler.catch_up_window"); got != "1h" {
		t.Errorf("scheduler catch-up window = %q, want 1h", got)
	}
	for _, name := range []string{
		"ssl_renewal", "geoip_update", "blocklist_update", "security_cleanup", "keyserver_retry",
		"cve_update", "update_check", "token_cleanup", "ip_block_cleanup", "log_rotation",
		"backup_daily", "backup_hourly", "disk_check", "database_check", "healthcheck_self",
		"tor_health", "i2p_health",
	} {
		if _, exists := tasks[name]; !exists {
			t.Errorf("required scheduler task %q is missing", name)
		}
	}
	for name, raw := range tasks {
		task, ok := raw.(map[string]any)
		if !ok {
			t.Fatalf("default scheduler task %q is %T, want map", name, raw)
		}
		if got := task["timeout"]; got != "1h" {
			t.Errorf("default scheduler task %q timeout = %v, want 1h", name, got)
		}
	}
	backupHourly, ok := tasks["backup_hourly"].(map[string]any)
	if !ok {
		t.Fatal("backup_hourly task is missing")
	}
	if backupHourly["enabled"] != false || backupHourly["schedule"] != "@hourly" || backupHourly["timeout"] != "1h" {
		t.Errorf("backup_hourly defaults = %#v, want disabled, @hourly, and 1h timeout", backupHourly)
	}
	if !validCronExpression("@hourly") {
		t.Error("validCronExpression(@hourly) = false, want true")
	}

	values := cloneMap(defaults)
	setValue(values, "server.scheduler.tasks.ssl_renewal.timeout", "invalid")
	validated := validateValues(values, defaults, map[string]sourceInfo{
		"server.scheduler.tasks.ssl_renewal.timeout": {file: "maintenance.yml", line: 3},
	})
	if got := nestedString(validated, "server.scheduler.tasks.ssl_renewal.timeout"); got != "1h" {
		t.Errorf("invalid scheduler task timeout = %q, want default %q", got, "1h")
	}

	setValue(values, "server.scheduler.timezone", "not/a-zone")
	setValue(values, "server.scheduler.catch_up_window", "0s")
	validated = validateValues(values, defaults, map[string]sourceInfo{
		"server.scheduler.timezone":        {file: "maintenance.yml", line: 4},
		"server.scheduler.catch_up_window": {file: "maintenance.yml", line: 5},
	})
	if got := nestedString(validated, "server.scheduler.timezone"); got != "America/New_York" {
		t.Errorf("invalid scheduler timezone = %q, want default America/New_York", got)
	}
	if got := nestedString(validated, "server.scheduler.catch_up_window"); got != "1h" {
		t.Errorf("invalid scheduler catch-up window = %q, want default 1h", got)
	}
}

func TestPART12ConfigurationDefaultsAndValidation(t *testing.T) {
	defaults := defaultValues()
	wantDefaults := map[string]any{
		"server.update.branch":                            "stable",
		"server.update.auto_install":                      false,
		"server.update.defer_days":                        0,
		"server.restore.max_archive_size":                 "20GB",
		"server.restore.max_expanded_size":                "50GB",
		"server.restore.max_files":                        1000000,
		"server.restore.max_path_length":                  4096,
		"server.import.max_archive_size":                  "1G",
		"server.import.max_expanded_size":                 "4G",
		"server.import.max_files":                         10000,
		"server.import.max_file_size":                     "512M",
		"server.import.max_ratio":                         100,
		"server.tokens.cookie_max_age":                    "1y",
		"server.tokens.idle_purge_days":                   0,
		"server.tokens.max_linked":                        25,
		"server.geoip.enabled":                            true,
		"server.security.reports.retention_days":          365,
		"server.notifications.database_error.failures":    3,
		"server.notifications.disk_low.threshold_percent": 85,
	}
	for path, want := range wantDefaults {
		if got := mustValueAt(defaults, path); !reflect.DeepEqual(got, want) {
			t.Errorf("default %s = %#v, want %#v", path, got, want)
		}
	}

	values := cloneMap(defaults)
	setValue(values, "server.update.branch", "development")
	setValue(values, "server.update.defer_days", 366)
	setValue(values, "server.restore.max_archive_size", "invalid")
	setValue(values, "server.import.max_ratio", 0)
	setValue(values, "server.tokens.max_linked", 0)
	setValue(values, "server.tokens.cookie_max_age", "0s")
	setValue(values, "server.geoip.deny_countries", []any{"us", "CA"})
	setValue(values, "server.security.reports.retention_days", 0)
	validated := validateValues(values, defaults, map[string]sourceInfo{})
	wantValidated := map[string]any{
		"server.update.branch":                   "devel",
		"server.update.defer_days":               0,
		"server.restore.max_archive_size":        "20GB",
		"server.import.max_ratio":                100,
		"server.tokens.max_linked":               25,
		"server.tokens.cookie_max_age":           "1y",
		"server.geoip.deny_countries":            []any{},
		"server.security.reports.retention_days": 365,
	}
	for path, want := range wantValidated {
		if got := mustValueAt(validated, path); !reflect.DeepEqual(got, want) {
			t.Errorf("validated %s = %#v, want %#v", path, got, want)
		}
	}
}

func TestUnknownConfigKeysWarnAndAreIgnored(t *testing.T) {
	tests := []struct {
		name        string
		values      map[string]any
		source      string
		wantWarning string
	}{
		{
			name:        "unknown key under known section",
			values:      map[string]any{"server": map[string]any{"limits": map[string]any{"mystery": true}}},
			source:      "web.yml",
			wantWarning: "key server.limits.mystery",
		},
		{
			name: "project section in app file",
			values: map[string]any{"timezone_data": map[string]any{
				"source": "embedded",
			}},
			source: "app.yml",
		},
		{
			name: "documented CLI download settings",
			values: map[string]any{"cli": map[string]any{"binary_download": map[string]any{
				"dir": "{data_dir}/cli", "require_auth": false,
			}}},
			source: "maintenance.yml",
		},
		{
			name: "unknown CLI download setting",
			values: map[string]any{"cli": map[string]any{"binary_download": map[string]any{
				"unexpected": true,
			}}},
			source:      "maintenance.yml",
			wantWarning: "key cli.binary_download.unexpected",
		},
		{
			name: "documented web security settings",
			values: map[string]any{"web": map[string]any{"security": map[string]any{
				"report_url": "https://example.test/security", "keyservers": []any{"keys.openpgp.org"},
				"expires": "{1year}", "policy": "Disclosure policy",
			}}},
			source: "web.yml",
		},
		{
			name: "unknown web security setting",
			values: map[string]any{"web": map[string]any{"security": map[string]any{
				"publish_pgp_key": false,
			}}},
			source:      "web.yml",
			wantWarning: "key web.security.publish_pgp_key",
		},
		{
			name: "operator page content with language map",
			values: map[string]any{"server": map[string]any{"branding": map[string]any{"content": map[string]any{
				"about": map[string]any{"format": "md", "body": map[string]any{"default": "About", "fr": "À propos"}},
			}}}},
			source: "branding.yml",
		},
		{
			name: "unknown operator content entry",
			values: map[string]any{"server": map[string]any{"branding": map[string]any{"content": map[string]any{
				"custom": map[string]any{"format": "md", "body": "extension"},
			}}}},
			source:      "branding.yml",
			wantWarning: "key server.branding.content.custom",
		},
		{
			name: "legacy section unknown key is preserved",
			values: map[string]any{"server": map[string]any{"logging": map[string]any{
				"operator_extension": "keep",
			}}},
			source:      "server.yml",
			wantWarning: "key server.logging",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			previousWriter := log.Writer()
			var output bytes.Buffer
			log.SetOutput(&output)
			t.Cleanup(func() { log.SetOutput(previousWriter) })
			warnUnknownConfigKeys(test.values, test.source, map[string]int{
				"server.limits.mystery":          7,
				"cli.binary_download.unexpected": 8,
				"web.security.publish_pgp_key":   9,
				"server.branding.content.custom": 4,
			})
			if test.wantWarning == "" && output.Len() != 0 {
				t.Fatalf("unexpected warning: %s", output.String())
			}
			if test.wantWarning != "" && !strings.Contains(output.String(), test.wantWarning) {
				t.Fatalf("warning output %q does not contain %q", output.String(), test.wantWarning)
			}
			if test.name == "legacy section unknown key is preserved" {
				if _, exists := valueAt(test.values, "server.logging.operator_extension"); !exists {
					t.Fatal("legacy unknown key was removed")
				}
			}
		})
	}
}

func TestUnknownConfigKeyDoesNotPreventLoading(t *testing.T) {
	path := filepath.Join(t.TempDir(), "server.yml")
	if err := os.WriteFile(path, []byte("server:\n  limits:\n    mystery: true\n"), 0o600); err != nil {
		t.Fatalf("write test config: %v", err)
	}
	cfg, err := loadMerged(path, false)
	if err != nil {
		t.Fatalf("load config with an unknown key: %v", err)
	}
	if cfg == nil {
		t.Fatal("load config with an unknown key returned nil config")
	}
}

func TestSecretConnectionURLDetection(t *testing.T) {
	for _, test := range []struct {
		url  string
		want bool
	}{
		{"redis://cache.example:6379/0", false},
		{"redis://:p@ss@cache.example:6379/0", true},
		{"libsql://db.example?authToken=token", true},
		{"libsql://db.example?%61uthToken=token", true},
	} {
		if got := hasURLCredential(test.url); got != test.want {
			t.Errorf("hasURLCredential(%q)=%v, want %v", test.url, got, test.want)
		}
	}
}

func TestInitOnlyEnvironmentSeedsFirstRunOnly(t *testing.T) {
	resetGlobalState(t)
	for _, name := range []string{"MODE", "SMTP_HOST", "SMTP_USERNAME", "SMTP_PASSWORD", "SMTP_FROM_NAME", "SMTP_FROM_EMAIL", "SMTP_TLS", "SMTP_PORT", "DATABASE_URL", "DB_TYPE", "DB_HOST", "DB_TOKEN", "DB_PORT", "DB_NAME", "DB_USER", "DB_PASSWORD", "DATABASE_DRIVER", "CACHE_URL", "CACHE_TYPE", "CACHE_HOST", "CACHE_PORT", "CACHE_DB", "CACHE_USER", "CACHE_PASSWORD", "I2P_ENABLED"} {
		t.Setenv(name, "")
	}
	t.Setenv("PORT", "12345")
	t.Setenv("LISTEN", "127.0.0.1")
	t.Setenv("APPLICATION_NAME", "Zone Desk")
	t.Setenv("APPLICATION_TAGLINE", "World clock reference")
	t.Setenv("DATABASE_DRIVER", "sqlite")

	dir := t.TempDir()
	path := filepath.Join(dir, "server.yml")
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load() first run: %v", err)
	}
	if cfg.Server.Port != "" || cfg.Server.Address != "[::]" {
		t.Fatalf("every-start listener variables seeded config: %q/%q", cfg.Server.Port, cfg.Server.Address)
	}
	if got := nestedString(cfg.Values, "server.branding.title"); got != "Zone Desk" {
		t.Fatalf("branding title = %q, want first-run application name", got)
	}
	if got := nestedString(cfg.Values, "server.branding.tagline"); got != "World clock reference" {
		t.Fatalf("branding description = %q, want first-run tagline", got)
	}

	t.Setenv("PORT", "23456")
	t.Setenv("LISTEN", "0.0.0.0")
	t.Setenv("APPLICATION_NAME", "Changed")
	t.Setenv("APPLICATION_TAGLINE", "Changed")
	cfg, err = Reload()
	if err != nil {
		t.Fatalf("Reload() after environment change: %v", err)
	}
	if cfg.Server.Port != "" || cfg.Server.Address != "[::]" || nestedString(cfg.Values, "server.branding.title") != "Zone Desk" {
		t.Fatalf("init-only values changed after reload: port=%q address=%q title=%q", cfg.Server.Port, cfg.Server.Address, nestedString(cfg.Values, "server.branding.title"))
	}
}

func TestSeparateCacheEnvironmentSeedsFirstRunOnly(t *testing.T) {
	resetGlobalState(t)
	t.Setenv("CACHE_URL", "")
	t.Setenv("CACHE_TYPE", "")
	t.Setenv("CACHE_HOST", "unix:///run/valkey/valkey.sock")
	t.Setenv("CACHE_PORT", "")
	t.Setenv("CACHE_DB", "2")
	t.Setenv("CACHE_USER", "cache-user")
	t.Setenv("CACHE_PASSWORD", "cache-password")
	dir := t.TempDir()
	path := filepath.Join(dir, "server.yml")
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load() with CACHE_* variables: %v", err)
	}
	if got := nestedString(cfg.Values, "server.cache.type"); got != "valkey" {
		t.Fatalf("cache type = %q", got)
	}
	if got := nestedString(cfg.Values, "server.cache.url"); got != "unix:///run/valkey/valkey.sock" {
		t.Fatalf("cache URL = %q", got)
	}
	if got := mustValueAt(cfg.Values, "server.cache.db"); got != 2 {
		t.Fatalf("cache database index = %#v", got)
	}
	secretData, err := os.ReadFile(filepath.Join(dir, "secrets.yml"))
	if err != nil {
		t.Fatalf("read seeded secrets: %v", err)
	}
	if !strings.Contains(string(secretData), "password: cache-password") {
		t.Fatalf("cache password was not saved to secrets.yml: %s", secretData)
	}
	t.Setenv("CACHE_PASSWORD", "changed-password")
	cfg, err = Reload()
	if err != nil {
		t.Fatalf("Reload() after changing CACHE_PASSWORD: %v", err)
	}
	if got := nestedString(cfg.Values, "server.cache.password"); got != "cache-password" {
		t.Fatalf("init-only CACHE_PASSWORD changed saved value: %q", got)
	}
}

func TestSeparateDatabaseEnvironmentSeedsFirstRunOnly(t *testing.T) {
	resetGlobalState(t)
	for _, name := range []string{"DATABASE_URL", "DATABASE_DRIVER", "DB_PASSWORD"} {
		t.Setenv(name, "")
	}
	t.Setenv("DB_TYPE", "libsql")
	t.Setenv("DB_HOST", "db.example.test")
	t.Setenv("DB_TOKEN", "database-token")
	t.Setenv("DB_PASSWORD", "legacy-password")
	previousWriter := log.Writer()
	var output bytes.Buffer
	log.SetOutput(&output)
	t.Cleanup(func() { log.SetOutput(previousWriter) })
	dir := t.TempDir()
	path := filepath.Join(dir, "server.yml")
	cfg, err := Load(path)
	if err != nil {
		t.Fatalf("Load() with DB_* variables: %v", err)
	}
	if got := nestedString(cfg.Values, "server.database.url"); got != "libsql://db.example.test" {
		t.Fatalf("database URL = %q", got)
	}
	if got := nestedString(cfg.Values, "server.database.token"); got != "database-token" {
		t.Fatalf("database token = %q", got)
	}
	secretData, err := os.ReadFile(filepath.Join(dir, "secrets.yml"))
	if err != nil {
		t.Fatalf("read seeded secrets: %v", err)
	}
	if !strings.Contains(string(secretData), "token: database-token") {
		t.Fatalf("database token was not saved to secrets.yml: %s", secretData)
	}
	if strings.Contains(string(secretData), "legacy-password") || strings.Contains(output.String(), "legacy-password") || !strings.Contains(output.String(), "DB_PASSWORD") {
		t.Fatalf("legacy DB_PASSWORD was not safely ignored: secrets=%s logs=%s", secretData, output.String())
	}
	t.Setenv("DB_HOST", "changed.example.test")
	cfg, err = Reload()
	if err != nil {
		t.Fatalf("Reload() after changing DB_HOST: %v", err)
	}
	if got := nestedString(cfg.Values, "server.database.url"); got != "libsql://db.example.test" {
		t.Fatalf("init-only DB_HOST changed saved connection: %q", got)
	}
}

func TestDatabaseHostWithoutTypeDoesNotFallBackToSQLite(t *testing.T) {
	resetGlobalState(t)
	for _, name := range []string{"DATABASE_URL", "DB_TYPE", "DATABASE_DRIVER", "DB_TOKEN", "DB_PORT", "DB_NAME", "DB_USER", "DB_PASSWORD"} {
		t.Setenv(name, "")
	}
	t.Setenv("DB_HOST", "database.example.test")
	dir := t.TempDir()
	cfg, err := Load(filepath.Join(dir, "server.yml"))
	if err != nil {
		t.Fatalf("Load() with incomplete DB_* settings: %v", err)
	}
	if got := nestedString(cfg.Values, "server.database.init_error"); !strings.Contains(got, "DB_TYPE") {
		t.Fatalf("missing DB_TYPE configuration error = %q", got)
	}
	if got := nestedString(cfg.Values, "server.database.driver"); got != "sqlite" {
		t.Fatalf("missing DB_TYPE changed configured driver: %q", got)
	}
	if got := nestedString(cfg.Values, "server.database.url"); got != "" {
		t.Fatalf("invalid DB_HOST was saved as a database URL: %q", got)
	}
}

func TestReloadUsesDefaultsAfterServerConfigRemoval(t *testing.T) {
	resetGlobalState(t)
	dir := t.TempDir()
	path := filepath.Join(dir, "server.yml")
	if err := os.WriteFile(path, []byte("server:\n  mode: development\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	cfg, err := Reload()
	if err != nil {
		t.Fatalf("Reload() after removing server.yml: %v", err)
	}
	if cfg.Server.Mode != "production" {
		t.Fatalf("removed configuration remained active: mode=%q", cfg.Server.Mode)
	}
}

func TestDatabaseDriverURLAliases(t *testing.T) {
	for scheme, want := range map[string]string{
		"libsql": "libsql", "turso": "libsql", "https": "libsql",
		"sqlite": "sqlite", "sqlite2": "sqlite", "sqlite3": "sqlite", "file": "sqlite",
		"redis": "", "": "",
	} {
		if got := databaseDriverForURL(scheme); got != want {
			t.Errorf("databaseDriverForURL(%q)=%q, want %q", scheme, got, want)
		}
	}
	if !sameDatabaseDriver("sqlite3", "sqlite") || !sameDatabaseDriver("turso", "libsql") || sameDatabaseDriver("sqlite", "libsql") {
		t.Fatal("database driver aliases were not normalized")
	}
}

func TestBackupRetentionValidation(t *testing.T) {
	defaults := defaultValues()
	values := cloneMap(defaults)
	setValue(values, "server.backup.retention.max_backups", 0)
	setValue(values, "server.backup.retention.keep_weekly", -2)
	setValue(values, "server.backup.retention.max_total_size", "150%")
	validated := validateValues(values, defaults, map[string]sourceInfo{})
	if got := valueAtInt(validated, "server.backup.retention.max_backups"); got != 1 {
		t.Fatalf("invalid max_backups = %d, want default 1", got)
	}
	if got := valueAtInt(validated, "server.backup.retention.keep_weekly"); got != 0 {
		t.Fatalf("invalid keep_weekly = %d, want default 0", got)
	}
	if got := nestedString(validated, "server.backup.retention.max_total_size"); got != "10%" {
		t.Fatalf("invalid max_total_size = %q, want default 10%%", got)
	}

	setValue(validated, "server.backup.retention.max_total_size", "off")
	validateBackupRetention(validated, defaults, map[string]sourceInfo{})
	if got := nestedString(validated, "server.backup.retention.max_total_size"); got != "0" {
		t.Fatalf("disabled max_total_size = %q, want 0", got)
	}
}

func valueAtInt(values map[string]any, path string) int {
	value, _ := valueAt(values, path)
	parsed, _ := integerValue(value)
	return parsed
}
