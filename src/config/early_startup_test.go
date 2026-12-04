package config

import (
	"os"
	"path/filepath"
	"testing"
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
