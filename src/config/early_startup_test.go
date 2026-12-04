package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestReadStartupSettingsReadsOnlyMergedStartupKeys(t *testing.T) {
	dir := t.TempDir()
	configPath := filepath.Join(dir, "server.yml")
	if err := os.MkdirAll(filepath.Join(dir, "server.d"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(configPath, []byte("server:\n  port: \"${EARLY_PORT}\"\n  address: 127.0.0.1\n  daemonize: false\n  pidfile: true\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "server.d", "10-lifecycle.yml"), []byte("server:\n  daemonize: true\n  pidfile: false\n  database: invalid-but-not-read\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "server.d", "20-listener.yml"), []byte("server:\n  address: \"[::1]\"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "secrets.yml"), []byte("not: valid: yaml"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("EARLY_PORT", "64042")
	got := ReadStartupSettings(configPath)
	want := StartupSettings{Port: "64042", Address: "[::1]", Daemonize: true, PIDFile: false}
	if got != want {
		t.Fatalf("ReadStartupSettings() = %+v, want %+v", got, want)
	}
}

func TestReadStartupSettingsDefaultsWithoutCreatingFiles(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "new-config")
	configPath := filepath.Join(dir, "server.yml")
	got := ReadStartupSettings(configPath)
	want := StartupSettings{Address: "[::]", PIDFile: true}
	if got != want {
		t.Fatalf("ReadStartupSettings() = %+v, want %+v", got, want)
	}
	if _, err := os.Stat(configPath); !os.IsNotExist(err) {
		t.Fatalf("startup peek created server.yml: stat error = %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "secrets.yml")); !os.IsNotExist(err) {
		t.Fatalf("startup peek accessed or created secrets.yml: stat error = %v", err)
	}
}

func TestReadStartupSettingsSkipsUnparseableFiles(t *testing.T) {
	dir := t.TempDir()
	configPath := filepath.Join(dir, "server.yml")
	if err := os.WriteFile(configPath, []byte("server:\n  daemonize: [invalid\n"), 0600); err != nil {
		t.Fatal(err)
	}
	got := ReadStartupSettings(configPath)
	want := StartupSettings{Address: "[::]", PIDFile: true}
	if got != want {
		t.Fatalf("ReadStartupSettings() = %+v, want defaults %+v", got, want)
	}
}

func TestLoadRenamesLegacyDropInDirectory(t *testing.T) {
	resetGlobalState(t)
	dir := t.TempDir()
	legacy := filepath.Join(dir, "yaml.d")
	if err := os.MkdirAll(legacy, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(legacy, "10-mode.yml"), []byte("server:\n  mode: development\n"), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load(filepath.Join(dir, "server.yml"))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Server.Mode != "development" {
		t.Fatalf("mode after legacy drop-in migration = %q, want development", cfg.Server.Mode)
	}
	if _, err := os.Stat(filepath.Join(dir, "server.d", "10-mode.yml")); err != nil {
		t.Fatalf("server.d drop-in missing after migration: %v", err)
	}
	if _, err := os.Stat(legacy); !os.IsNotExist(err) {
		t.Fatalf("legacy yaml.d still exists after migration: %v", err)
	}
}

func TestConfigMigrationPreservesCommentsAndBacksUpOriginalFiles(t *testing.T) {
	dir := t.TempDir()
	configPath := filepath.Join(dir, "server.yml")
	original := []byte("# base comment\nserver:\n  # keep listener details\n  address: '[::]' # unchanged listener\n  admin:\n    email: admin@example.org\n  token: legacy-token\n")
	if err := os.WriteFile(configPath, original, 0600); err != nil {
		t.Fatal(err)
	}
	secretPath := filepath.Join(dir, "secrets.yml")
	secretData := []byte("# operator secret comment\nserver:\n  token: existing-token\n")
	if err := os.WriteFile(secretPath, secretData, 0600); err != nil {
		t.Fatal(err)
	}
	if err := migrateConfigLayout(configPath); err != nil {
		t.Fatalf("migrateConfigLayout() error: %v", err)
	}
	backup, err := os.ReadFile(configPath + ".bak")
	if err != nil {
		t.Fatalf("read migration backup: %v", err)
	}
	if string(backup) != string(original) {
		t.Fatalf("migration backup changed bytes:\n got %q\nwant %q", backup, original)
	}
	config, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"# base comment", "# keep listener details", "# unchanged listener", "address: '[::]'", "contact:", "admin@example.org"} {
		if !strings.Contains(string(config), want) {
			t.Errorf("migrated server.yml missing %q:\n%s", want, config)
		}
	}
	secrets, err := os.ReadFile(secretPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(secrets), "# operator secret comment") || !strings.Contains(string(secrets), "token: existing-token") {
		t.Fatalf("existing secret comment or winning credential changed:\n%s", secrets)
	}
}

func TestConfigMigrationMovesRenamedKeyComments(t *testing.T) {
	dir := t.TempDir()
	configPath := filepath.Join(dir, "server.yml")
	original := []byte("server:\n  # logging section detail\n  logging:\n    # level explanation\n    level: debug # preserve inline detail\n")
	if err := os.WriteFile(configPath, original, 0600); err != nil {
		t.Fatal(err)
	}
	if err := migrateConfigLayout(configPath); err != nil {
		t.Fatalf("migrateConfigLayout() error: %v", err)
	}
	data, err := os.ReadFile(configPath)
	if err != nil {
		t.Fatal(err)
	}
	var document yaml.Node
	if err := yaml.Unmarshal(data, &document); err != nil {
		t.Fatalf("parse migrated config: %v", err)
	}
	root := document.Content[0]
	logs := configYAMLKeyNode(root, "server.logs")
	if logs == nil || !strings.Contains(logs.HeadComment, "logging section detail") {
		t.Errorf("renamed section comment not attached to server.logs: %#v", logs)
	}
	level := configYAMLValueNode(root, "server.logs.level")
	if level == nil {
		t.Fatal("migrated server.logs.level is missing")
	}
	levelKey := configYAMLKeyNode(root, "server.logs.level")
	if !strings.Contains(levelKey.HeadComment, "level explanation") || !strings.Contains(level.LineComment, "preserve inline detail") {
		t.Errorf("renamed key comments were not preserved on server.logs.level: key=%#v value=%#v", levelKey, level)
	}
}
