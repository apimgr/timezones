package app

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/apimgr/timezones/src/config"
	"github.com/apimgr/timezones/src/geoip"
)

func TestOpenDatabaseRejectsEnvironmentSelectionError(t *testing.T) {
	cfg := &config.Config{Server: config.ServerConfig{Database: map[string]any{
		"driver": "sqlite", "init_error": "DB_TYPE is required for DB_HOST",
	}}}
	store, err := openDatabase(cfg, t.TempDir(), nil)
	if store != nil || err == nil || !strings.Contains(err.Error(), "DB_TYPE") {
		t.Fatalf("openDatabase() = (%v, %v), want DB_TYPE configuration error", store, err)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(request *http.Request) (*http.Response, error) {
	return f(request)
}

func TestRunServesAndShutsDownOnContextCancellation(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("create test listener: %v", err)
	}
	defer listener.Close()
	port := listener.Addr().(*net.TCPAddr).Port
	root := projectTempDir(t)
	configDir := filepath.Join(root, "config")
	dataDir := filepath.Join(root, "data")
	cacheDir := filepath.Join(root, "cache")
	logsDir := filepath.Join(root, "logs")
	backupDir := filepath.Join(root, "backup")
	t.Setenv("DATABASE_DIR", filepath.Join(dataDir, "db"))
	if err := os.MkdirAll(configDir, 0700); err != nil {
		t.Fatalf("create config directory: %v", err)
	}
	configFile := "server:\n  port: \"" + strconv.Itoa(port) + "\"\n  address: 127.0.0.1\n"
	if err := os.WriteFile(filepath.Join(configDir, "server.yml"), []byte(configFile), 0600); err != nil {
		t.Fatalf("write config file: %v", err)
	}
	timezoneData, err := os.ReadFile(filepath.Join("..", "data", "timezones.json"))
	if err != nil {
		t.Fatalf("read embedded timezone source: %v", err)
	}
	ready := make(chan struct{})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	result := make(chan error, 1)
	go func() {
		result <- run(ctx, Config{
			Build: BuildInfo{Version: "test", CommitID: "test"}, TimezoneData: timezoneData,
			Port: strconv.Itoa(port), Address: "127.0.0.1", ConfigDir: configDir,
			DataDir: dataDir, CacheDir: cacheDir, LogsDir: logsDir, BackupDir: backupDir,
			Listener: listener, Ready: ready, TokenDisclosure: func(string) {},
			GeoIPUpdater: geoip.NewUpdater(&http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
				return nil, errors.New("network disabled by test")
			})}, "https://geoip.test/latest", "https://geoip.test/checksum"),
		})
	}()
	select {
	case <-ready:
	case err := <-result:
		t.Fatalf("application exited before ready: %v", err)
	case <-time.After(10 * time.Second):
		t.Fatal("application did not become ready")
	}
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	response, err := client.Get("http://" + listener.Addr().String() + "/api/v1/")
	if err != nil {
		t.Fatalf("request application: %v", err)
	}
	_ = response.Body.Close()
	if response.StatusCode != http.StatusMovedPermanently || response.Header.Get("Location") != "/api/v1" {
		t.Fatalf("GET /api/v1/ status/location = %d/%q, want %d/%q", response.StatusCode, response.Header.Get("Location"), http.StatusMovedPermanently, "/api/v1")
	}
	cancel()
	select {
	case err := <-result:
		if err != nil {
			t.Fatalf("application shutdown: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("application did not shut down after cancellation")
	}
}

func TestRunEarlyCommandDispatch(t *testing.T) {
	t.Setenv("CONFIG_DIR", projectTempDir(t))
	if err := run(context.Background(), Config{ShowHelp: true}); err != nil {
		t.Fatalf("help command: %v", err)
	}
	if err := run(context.Background(), Config{ShowVersion: true}); err != nil {
		t.Fatalf("version command: %v", err)
	}
	if err := run(context.Background(), Config{Service: "invalid"}); err == nil {
		t.Fatal("invalid service command unexpectedly succeeded")
	}
	if err := run(context.Background(), Config{UpdateCommand: "invalid"}); err == nil {
		t.Fatal("invalid update command unexpectedly succeeded")
	}
	if err := run(context.Background(), Config{Maintenance: "update", Args: []string{"invalid"}}); err == nil {
		t.Fatal("invalid maintenance update unexpectedly succeeded")
	}
	if err := run(context.Background(), Config{Maintenance: "unknown"}); err != nil {
		t.Fatalf("unknown maintenance usage: %v", err)
	}
}

func TestServerHelpMatchesRequiredListenerAndModeDefaults(t *testing.T) {
	readEnd, writeEnd, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	previous := os.Stdout
	os.Stdout = writeEnd
	printHelp()
	_ = writeEnd.Close()
	os.Stdout = previous
	output, err := io.ReadAll(readEnd)
	_ = readEnd.Close()
	if err != nil {
		t.Fatal(err)
	}
	help := string(output)
	for _, expected := range []string{
		"--mode {production|development|debug}  - Application mode (default: production)",
		"--address ADDR                         - Listen address (default: [::], dual-stack; 0.0.0.0 if the host has no IPv6)",
		"--port PORT                            - Listen port (default: random 64xxx, 80 in container)",
		"--mode development --port 3000",
	} {
		if !strings.Contains(help, expected) {
			t.Errorf("server help does not contain %q", expected)
		}
	}
	for _, stale := range []string{"default: 8080", "default: 0.0.0.0", "(dev, prod)", "--mode dev --port 8080"} {
		if strings.Contains(help, stale) {
			t.Errorf("server help contains stale wording %q", stale)
		}
	}
}

func TestRunStatusRequiresConfiguredPort(t *testing.T) {
	t.Setenv("INVOCATION_ID", "timezones-test")
	t.Setenv("PORT", "")
	t.Setenv("LISTEN", "")
	configDir := filepath.Join(projectTempDir(t), "config")
	if err := os.MkdirAll(configDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(configDir, "server.yml"), []byte("server:\n  address: 127.0.0.1\n"), 0600); err != nil {
		t.Fatal(err)
	}
	err := run(context.Background(), Config{ShowStatus: true, ConfigDir: configDir})
	if err == nil || err.Error() != serverCLIText("status_port_missing") {
		t.Fatalf("status command error = %v; want missing-port error", err)
	}
}
