package app

import (
	"context"
	"os"
	"os/user"
	"path/filepath"
	"strings"
	"testing"

	"github.com/apimgr/timezones/src/blocklist"
	"github.com/apimgr/timezones/src/config"
	"github.com/apimgr/timezones/src/database"
)

func TestBlocklistConfigMappingAndTrustedProxyNetworks(t *testing.T) {
	settings := blocklistConfigFromValues(map[string]any{
		"server": map[string]any{
			"security": map[string]any{"blocklists": map[string]any{
				"enabled": false, "auto_update": false, "action": "drop", "reject_message": "denied", "log_blocked": false,
				"extra_sources": []any{map[string]any{"id": "domains", "type": "domain", "url": "https://lists.example/domains", "enabled": false}},
			}},
			"trusted_proxies": map[string]any{"additional": []any{"198.51.100.7", "2001:db8::/32", "invalid"}},
		},
	})
	if settings.Enabled || settings.AutoUpdate || settings.Action != "drop" || settings.RejectMessage != "denied" || settings.LogBlocked || len(settings.ExtraSources) != 1 {
		t.Fatalf("blocklist settings mapping = %#v", settings)
	}
	if err := blocklist.ValidateConfig(settings); err != nil {
		t.Fatalf("valid mapped blocklist settings: %v", err)
	}
	proxies := trustedProxyNetworks(map[string]any{"server": map[string]any{"trusted_proxies": map[string]any{"additional": []any{"198.51.100.7", "2001:db8::/32", "bad"}}}})
	if len(proxies) != 2 || proxies[0].String() != "198.51.100.7/32" || proxies[1].String() != "2001:db8::/32" {
		t.Fatalf("trusted proxy prefixes = %#v", proxies)
	}
}

func TestMaintenanceSchedulerDatabaseCheckAndDisabledBlocklist(t *testing.T) {
	store, err := database.Open(context.Background(), database.Options{Driver: "sqlite", Path: filepath.Join(t.TempDir(), "server.db")})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	cfg := config.DefaultConfig()
	if err := runMaintenanceSchedulerTask(context.Background(), "database_check", cfg, store, t.TempDir(), t.TempDir()); err != nil {
		t.Fatalf("database_check: %v", err)
	}
	serverValues := cfg.Values["server"].(map[string]any)
	securityValues := serverValues["security"].(map[string]any)
	blocklistValues := securityValues["blocklists"].(map[string]any)
	blocklistValues["enabled"] = false
	if err := runMaintenanceSchedulerTask(context.Background(), "blocklist_update", cfg, store, t.TempDir(), t.TempDir()); err != nil {
		t.Fatalf("disabled blocklist_update: %v", err)
	}
	if err := runMaintenanceSchedulerTask(context.Background(), "missing_task", cfg, store, t.TempDir(), t.TempDir()); err == nil {
		t.Fatal("unknown maintenance task succeeded")
	}
}

func TestMaintenanceTokenAndSchedulerListings(t *testing.T) {
	root := projectTempDir(t)
	configDir := filepath.Join(root, "config")
	dataDir := filepath.Join(root, "data")
	if err := os.MkdirAll(configDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(configDir, "server.yml"), []byte("server: {}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(configDir, "secrets.yml"), []byte("server:\n  token: synthetic-maintenance-token\n"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DATABASE_DIR", filepath.Join(dataDir, "db"))
	if err := runTokenMaintenance(configDir, dataDir, []string{"list"}); err != nil {
		t.Fatalf("list operator tokens: %v", err)
	}
	if err := runSchedulerMaintenance(configDir, dataDir, []string{"list"}); err != nil {
		t.Fatalf("list scheduler tasks: %v", err)
	}
	schedulerStore, err := openDatabase(config.DefaultConfig(), dataDir, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, task := range []database.SchedulerTask{
		{ID: "database_check", Name: "Database check", Schedule: "@every 1m", Enabled: true},
		{ID: "backup_hourly", Name: "Hourly backup", Schedule: "@hourly", Enabled: false},
	} {
		if err := schedulerStore.UpsertSchedulerTask(context.Background(), task); err != nil {
			t.Fatal(err)
		}
	}
	if err := schedulerStore.Close(); err != nil {
		t.Fatal(err)
	}
	for _, arguments := range [][]string{{"show", "database_check"}, {"run", "database_check"}, {"history", "database_check"}, {"enable", "backup_hourly"}, {"disable", "backup_hourly"}} {
		if err := runSchedulerMaintenance(configDir, dataDir, arguments); err != nil {
			t.Errorf("scheduler command %v: %v", arguments, err)
		}
	}
	for _, arguments := range [][]string{nil, {"show"}, {"list", "extra"}, {"unknown", "task"}} {
		if err := runSchedulerMaintenance(configDir, dataDir, arguments); err == nil {
			t.Errorf("scheduler command %v unexpectedly succeeded", arguments)
		}
	}
	for _, arguments := range [][]string{nil, {"create"}, {"revoke"}} {
		if err := runTokenMaintenance(configDir, dataDir, arguments); err == nil {
			t.Errorf("token command %v unexpectedly succeeded", arguments)
		}
	}
	if strings.Contains(string(mustRead(t, filepath.Join(configDir, "server.yml"))), "synthetic-maintenance-token") {
		t.Fatal("maintenance command copied the operator token into server.yml")
	}
}

func TestPGPMaintenanceGeneratesProtectedKeypairAndMetadata(t *testing.T) {
	root := projectTempDir(t)
	configDir := filepath.Join(root, "config")
	dataDir := filepath.Join(root, "data")
	logsDir := filepath.Join(root, "logs")
	if err := os.MkdirAll(configDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(configDir, "server.yml"), []byte("server: {}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(configDir, "secrets.yml"), []byte("server:\n  token: synthetic-pgp-maintenance-token\n"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DATABASE_DIR", filepath.Join(dataDir, "db"))
	timezoneData, err := os.ReadFile(filepath.Join("..", "data", "timezones.json"))
	if err != nil {
		t.Fatal(err)
	}
	previousTimezoneData := timezonesJSON
	timezonesJSON = timezoneData
	t.Cleanup(func() { timezonesJSON = previousTimezoneData })
	if err := runPGPMaintenanceCommand("generate", nil, configDir, dataDir, logsDir); err != nil {
		t.Fatalf("generate PGP keypair: %v", err)
	}
	privateInfo, err := os.Stat(filepath.Join(configDir, "security", "pgp.priv.asc.enc"))
	if err != nil || privateInfo.Mode().Perm() != 0600 {
		t.Fatalf("encrypted private key mode = %v, %v; want 600", privateInfo, err)
	}
	if _, err := os.Stat(filepath.Join(configDir, "security", "pgp.pub.asc")); err != nil {
		t.Fatalf("public key was not written: %v", err)
	}
	publicOutput := filepath.Join(root, "public.asc")
	if err := runPGPMaintenanceCommand("export", []string{"public", publicOutput}, configDir, dataDir, logsDir); err != nil {
		t.Fatalf("export public key: %v", err)
	}
	publicInfo, err := os.Stat(publicOutput)
	if err != nil || publicInfo.Mode().Perm() != 0644 {
		t.Fatalf("exported public key mode = %v, %v; want 644", publicInfo, err)
	}
	if err := runPGPMaintenanceCommand("export", []string{"public", publicOutput}, configDir, dataDir, logsDir); err == nil {
		t.Fatal("public key export unexpectedly overwrote an existing file")
	}
	privateOutput := filepath.Join(root, "private.asc")
	previousStdin := os.Stdin
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := writer.WriteString("test export reason\nEXPORT\n"); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	os.Stdin = reader
	privateErr := runPGPMaintenanceCommand("export", []string{"private", privateOutput}, configDir, dataDir, logsDir)
	os.Stdin = previousStdin
	_ = reader.Close()
	if privateErr != nil {
		t.Fatalf("export private key with reason and confirmation: %v", privateErr)
	}
	privateExportInfo, err := os.Stat(privateOutput)
	if err != nil || privateExportInfo.Mode().Perm() != 0600 {
		t.Fatalf("exported private key mode = %v, %v; want 600", privateExportInfo, err)
	}
	audit, err := os.ReadFile(filepath.Join(logsDir, "audit.log"))
	if err != nil || !strings.Contains(string(audit), `"event":"security.private_key_exported"`) || !strings.Contains(string(audit), `"ip":"local"`) || !strings.Contains(string(audit), `"id":"`+currentTestOSUser(t)+`"`) || !strings.Contains(string(audit), `"os_user":"`+currentTestOSUser(t)+`"`) || !strings.Contains(string(audit), `"reason":"test export reason"`) {
		t.Fatalf("private-key export audit event = %s, %v", audit, err)
	}
	if err := runPGPMaintenanceCommand("rotate", nil, configDir, dataDir, logsDir); err != nil {
		t.Fatalf("rotate PGP keypair: %v", err)
	}
	if err := runPGPMaintenanceCommand("publish", nil, configDir, dataDir, logsDir); err != nil {
		t.Fatalf("publish PGP keypair with no configured keyservers: %v", err)
	}
	if err := withMaintenanceStdin(t, "DELETE PGP KEY\n", func() error {
		return runPGPMaintenanceCommand("delete", nil, configDir, dataDir, logsDir)
	}); err != nil {
		t.Fatalf("delete PGP keypair after confirmation: %v", err)
	}
	if err := withMaintenanceStdin(t, "IMPORT\n", func() error {
		return runPGPMaintenanceCommand("import", []string{privateOutput}, configDir, dataDir, logsDir)
	}); err != nil {
		t.Fatalf("import exported PGP keypair after confirmation: %v", err)
	}
	store, err := database.Open(context.Background(), database.Options{Driver: "sqlite", Path: filepath.Join(dataDir, "db", "server.db")})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	metadata, err := store.GetSecurityPGPMetadata(context.Background())
	if err != nil || metadata.Fingerprint == "" || metadata.ExpiresAt == "" {
		t.Fatalf("PGP key metadata = %#v, %v", metadata, err)
	}
	if metadata.Revoked {
		t.Fatal("imported PGP key metadata remains revoked")
	}
	if err := runSecurityMaintenance("security", configDir, dataDir, logsDir, []string{"list"}); err != nil {
		t.Fatalf("list security reports: %v", err)
	}
	if err := runSecurityMaintenance("security", configDir, dataDir, logsDir, []string{"show", "invalid"}); err == nil {
		t.Fatal("invalid security tracking ID was accepted")
	}
	if err := runSecurityMaintenance("unknown", configDir, dataDir, logsDir, nil); err == nil {
		t.Fatal("unknown security maintenance namespace was accepted")
	}
}

func currentTestOSUser(t *testing.T) string {
	t.Helper()
	current, err := user.Current()
	if err != nil {
		t.Fatalf("user.Current(): %v", err)
	}
	return current.Username
}

func withMaintenanceStdin(t *testing.T, input string, run func() error) error {
	t.Helper()
	previous := os.Stdin
	reader, writer, err := os.Pipe()
	if err != nil {
		return err
	}
	if _, err := writer.WriteString(input); err != nil {
		_ = reader.Close()
		_ = writer.Close()
		return err
	}
	if err := writer.Close(); err != nil {
		_ = reader.Close()
		return err
	}
	os.Stdin = reader
	defer func() {
		os.Stdin = previous
		_ = reader.Close()
	}()
	return run()
}

func mustRead(t *testing.T, path string) []byte {
	t.Helper()
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return content
}
