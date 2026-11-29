package app

import (
	"context"
	"database/sql"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/apimgr/timezones/src/config"
	"github.com/apimgr/timezones/src/overlay"
)

func TestConfigCoercion(t *testing.T) {
	for _, test := range []struct {
		name  string
		value any
		want  int
	}{
		{name: "int", value: 4, want: 4},
		{name: "int64", value: int64(5), want: 5},
		{name: "float", value: float64(6), want: 6},
		{name: "string", value: "7", want: 7},
		{name: "invalid string", value: "bad", want: 0},
		{name: "other", value: true, want: 0},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := configInt(test.value); got != test.want {
				t.Fatalf("configInt(%v) = %d, want %d", test.value, got, test.want)
			}
		})
	}

	if got := configDuration("2m"); got != 2*time.Minute {
		t.Fatalf("configDuration(2m) = %s, want 2m", got)
	}
	if got := configDuration("bad"); got != 0 {
		t.Fatalf("configDuration(bad) = %s, want 0", got)
	}
}

func TestOptionalStringFlag(t *testing.T) {
	var flag optionalStringFlag
	if !flag.IsBoolFlag() || flag.String() != "" {
		t.Fatalf("initial optional flag state = %q, bool=%t", flag.String(), flag.IsBoolFlag())
	}
	if err := flag.Set("false"); err != nil {
		t.Fatalf("Set(false) error = %v", err)
	}
	if flag.String() != "false" {
		t.Fatalf("optional flag value = %q, want false", flag.String())
	}
	if err := flag.Set("true"); err != nil || flag.String() != "true" {
		t.Fatalf("Set(true) = %q, error = %v", flag.String(), err)
	}
}

func TestOverlayConfigurationMappingAndHealth(t *testing.T) {
	values := map[string]any{"server": map[string]any{
		"tor": map[string]any{"binary": "/usr/bin/tor", "expose": true, "contact_email": "security@example.invalid", "use_network": true, "max_circuits": 16, "startup_timeout": 30, "circuit_timeout": 45, "bootstrap_timeout": 90, "safe_logging": true, "max_streams_per_circuit": 80, "close_circuit_on_stream_limit": true, "bandwidth_rate": "2 MB", "bandwidth_burst": "3 MB", "max_monthly_bandwidth": "unlimited", "num_intro_points": 4, "virtual_port": 81},
		"i2p": map[string]any{"enabled": true, "expose": true, "binary": "/usr/bin/i2pd", "sam_address": "127.0.0.1:7657", "virtual_port": 82, "inbound_length": 2, "outbound_length": 4, "inbound_quantity": 6, "outbound_quantity": 7, "signature_type": 11, "bootstrap_timeout": 240},
	}}
	tor := overlayConfig(values, "tor")
	if tor.Binary != "/usr/bin/tor" || !tor.Expose || !tor.UseNetwork || tor.MaxCircuits != 16 || tor.VirtualPort != 81 {
		t.Fatalf("mapped Tor config = %+v", tor)
	}
	i2p := configI2P(values)
	if !i2p.Enabled || !i2p.Expose || i2p.Binary != "/usr/bin/i2pd" || i2p.SAMAddress != "127.0.0.1:7657" || i2p.InboundQuantity != 6 || i2p.OutboundQuantity != 7 {
		t.Fatalf("mapped I2P config = %+v", i2p)
	}
	tests := []struct {
		state            overlay.State
		enabled, running bool
		want             string
	}{
		{overlay.StateDisabled, false, false, "disabled"}, {overlay.StateStarting, true, false, "starting"},
		{overlay.StateRunning, true, true, "healthy"}, {overlay.StateError, true, false, "unavailable"},
	}
	for _, test := range tests {
		status := torHealth(overlay.TorStatus{Enabled: test.enabled, Running: test.running, State: test.state})
		if status["status"] != test.want || status["enabled"] != test.enabled {
			t.Errorf("Tor status for %q = %#v", test.state, status)
		}
	}
	if got := i2pHealth(overlay.I2PStatus{Enabled: true, Running: true, State: overlay.StateRunning, Status: "healthy", Provider: "sam"}); got["status"] != "healthy" || got["provider"] != "sam" {
		t.Fatalf("I2P health = %#v", got)
	}
}

func TestConfigI2PExplicitValueDetection(t *testing.T) {
	root := projectTempDir(t)
	path := filepath.Join(root, "server.yml")
	if err := os.WriteFile(path, []byte("server:\n  i2p:\n    enabled: false\n"), 0600); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{Sources: []string{path}}
	if !configHasExplicitI2P(cfg) {
		t.Fatal("explicit I2P setting not detected")
	}
	if configHasExplicitI2P(&config.Config{Sources: []string{filepath.Join(root, "missing.yml")}}) {
		t.Fatal("missing config file reported as explicit")
	}
	values := map[string]any{}
	setConfigValue(values, true, "server", "i2p", "enabled")
	if !configBoolValue(values, "server", "i2p", "enabled") || configStringValue(values, "server", "missing") != "" {
		t.Fatalf("nested config helpers produced %v", values)
	}
}

func TestRandomUnusedPortAndListenerConfig(t *testing.T) {
	port, err := randomUnusedPort()
	if err != nil {
		t.Fatalf("randomUnusedPort() error = %v", err)
	}
	var selected int
	if _, err := fmt.Sscan(port, &selected); err != nil || selected < 64000 || selected > 64999 {
		t.Fatalf("random port = %q, want 64000-64999", port)
	}
	listener, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", port))
	if err != nil {
		t.Fatalf("selected port %q could not be bound: %v", port, err)
	}
	_ = listener.Close()

	configDir := t.TempDir()
	configPath := filepath.Join(configDir, "server.yml")
	if err := os.WriteFile(configPath, []byte("server:\n  port: \"8123\"\n  address: \"127.0.0.1\"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	gotPort, gotAddress := readServerListenerConfig(configDir)
	if gotPort != "8123" || gotAddress != "127.0.0.1" {
		t.Fatalf("listener config = %q, %q", gotPort, gotAddress)
	}
}

func TestDatabaseStartupAndSecretPersistence(t *testing.T) {
	dataDir := projectTempDir(t)
	databaseDir := filepath.Join(dataDir, "db")
	t.Setenv("DATABASE_DIR", databaseDir)
	cfg := &config.Config{Server: config.ServerConfig{Database: map[string]any{"driver": "sqlite"}}}
	store, err := openDatabase(cfg, dataDir, map[string]string{"installation_secret": "legacy-value"})
	if err != nil {
		t.Fatalf("openDatabase() error = %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	databasePath := filepath.Join(databaseDir, "server.db")
	if _, err := os.Stat(databasePath); err != nil {
		t.Fatalf("SQLite database was not created at %q: %v", databasePath, err)
	}
	var installationSecret string
	if err := store.Read(context.Background(), func(ctx context.Context, db *sql.DB) error {
		return db.QueryRowContext(ctx, "SELECT value FROM app_secrets WHERE name=?", "installation_secret").Scan(&installationSecret)
	}); err != nil {
		t.Fatalf("read imported installation secret: %v", err)
	}
	if installationSecret != "legacy-value" {
		t.Fatalf("database default replaced imported installation secret: %q", installationSecret)
	}
	if err := persistLegacySecrets(store, cfg, map[string]string{"server.token": "adm_test"}); err != nil {
		t.Fatalf("persistLegacySecrets() error = %v", err)
	}
	if err := persistLegacySecrets(store, cfg, map[string]string{"server.token": "adm_replacement"}); err != nil {
		t.Fatalf("persistLegacySecrets() second call error = %v", err)
	}
	var value string
	if err := store.Read(context.Background(), func(ctx context.Context, db *sql.DB) error {
		return db.QueryRowContext(ctx, "SELECT value FROM app_secrets WHERE name=?", "server.token").Scan(&value)
	}); err != nil {
		t.Fatalf("read imported secret: %v", err)
	}
	if value != "adm_test" {
		t.Fatalf("legacy secret changed on duplicate import: %q", value)
	}

	if err := writeSecretAuditEvent(store, cfg, "config.secret_generated", "server.token"); err != nil {
		t.Fatalf("writeSecretAuditEvent() error = %v", err)
	}
	var action, details string
	if err := store.Read(context.Background(), func(ctx context.Context, db *sql.DB) error {
		return db.QueryRowContext(ctx, "SELECT action,details FROM audit_log WHERE action=?", "config.secret_generated").Scan(&action, &details)
	}); err != nil {
		t.Fatalf("read generated-secret audit event: %v", err)
	}
	if action != "config.secret_generated" || details != `{"key":"server.token"}` {
		t.Fatalf("unexpected audit entry: action=%q details=%q", action, details)
	}
}

func TestResolveDatabaseDir(t *testing.T) {
	for _, test := range []struct {
		name       string
		dataDir    string
		configured string
		want       string
		wantErr    bool
	}{
		{name: "native default", dataDir: "/var/lib/timezones", want: "/var/lib/timezones/db"},
		{name: "container default", dataDir: "/var/lib/timezones", want: "/var/lib/timezones/db"},
		{name: "environment override", dataDir: "/var/lib/timezones", configured: "/mnt/sqlite", want: "/mnt/sqlite"},
		{name: "reject traversal", dataDir: "/var/lib/timezones", configured: "../outside", wantErr: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			got, err := resolveDatabaseDir(test.dataDir, test.configured)
			if (err != nil) != test.wantErr {
				t.Fatalf("resolveDatabaseDir() error = %v, wantErr %t", err, test.wantErr)
			}
			if err == nil && got != test.want {
				t.Fatalf("resolveDatabaseDir() = %q, want %q", got, test.want)
			}
		})
	}
}

func projectTempDir(t *testing.T) string {
	t.Helper()
	base := filepath.Join(os.TempDir(), "apimgr")
	if err := os.MkdirAll(base, 0700); err != nil {
		t.Fatalf("create project temp root: %v", err)
	}
	dir, err := os.MkdirTemp(base, "timezones-")
	if err != nil {
		t.Fatalf("create project temp directory: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}
