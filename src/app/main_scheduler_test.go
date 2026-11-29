package app

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/apimgr/timezones/src/common/logging"
)

func TestRotateConfiguredLogsUsesPerLogPolicy(t *testing.T) {
	logDir := t.TempDir()
	values := map[string]any{"server": map[string]any{"logs": map[string]any{
		"defaults": map[string]any{"keep": "forever"},
		"server":   map[string]any{"rotate": "1MB"},
	}}}
	manager, err := logging.Open(logDir, values, false)
	if err != nil {
		t.Fatalf("open logs: %v", err)
	}
	t.Cleanup(func() { _ = manager.Close() })
	if err := manager.Log("INFO", "start"); err != nil {
		t.Fatalf("write initial log: %v", err)
	}
	serverLog := filepath.Join(logDir, "server.log")
	file, err := os.OpenFile(serverLog, os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.Write(make([]byte, 1024*1024)); err != nil {
		t.Fatal(err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	if err := rotateConfiguredLogs(manager); err != nil {
		t.Fatalf("rotate logs: %v", err)
	}
	if _, err := os.Stat(serverLog); err != nil {
		t.Fatalf("active log was not reopened: %v", err)
	}
	archives, err := filepath.Glob(filepath.Join(logDir, "server-*.log"))
	if err != nil {
		t.Fatal(err)
	}
	if len(archives) != 1 {
		t.Fatalf("rotated archives = %d, want 1", len(archives))
	}
	if info, err := os.Stat(archives[0]); err != nil || info.ModTime().After(time.Now()) {
		t.Fatalf("invalid archive: %v", err)
	}
}
