package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/spf13/viper"
)

func TestAppendCLILogRotatesAndHonorsRetention(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cli.log")
	for _, line := range [][]byte{[]byte("one\n"), []byte("two\n"), []byte("tri\n")} {
		if err := appendCLILog(path, line, "4MB", "2"); err != nil {
			t.Fatalf("appendCLILog(%q): %v", line, err)
		}
	}
	activeInfo, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if activeInfo.Size() != int64(len("one\ntwo\ntri\n")) {
		t.Fatalf("active log size = %d, want all entries", activeInfo.Size())
	}
	if err := appendCLILog(path, []byte(strings.Repeat("x", (4<<20)-5)+"\n"), "4MB", "2"); err != nil {
		t.Fatalf("appendCLILog(size rotation): %v", err)
	}
	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	rotatedCount := 0
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), filepath.Base(path)+".") {
			rotatedCount++
		}
	}
	if rotatedCount != 1 {
		t.Fatalf("rotated log count = %d, want one retained file", rotatedCount)
	}
}

func TestAppendCLILogRejectsUnsafePathAndInvalidLimits(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cli.log")
	if err := os.Mkdir(path, 0700); err != nil {
		t.Fatal(err)
	}
	if err := appendCLILog(path, []byte("entry\n"), "100MB", "2"); err == nil {
		t.Fatal("directory log path was accepted")
	}
	if err := appendCLILog(filepath.Join(t.TempDir(), "other.log"), []byte("entry\n"), "1MB", "none"); err != nil {
		t.Fatalf("valid non-rotating log append failed: %v", err)
	}
	if _, err := parseCLILogRotation("weekly,invalid"); err == nil {
		t.Fatal("invalid rotation policy was accepted")
	}
	if _, err := parseCLILogRetention("0d"); err == nil {
		t.Fatal("zero retention age was accepted")
	}
}

func TestRecordCLIStartRespectsLoggingLevelAndLimits(t *testing.T) {
	path := filepath.Join(t.TempDir(), "logs", "cli.log")
	cfg := viper.New()
	setCLIDefaults(cfg)
	cfg.Set("logging.file", path)
	if err := recordCLIStart(cfg); err != nil {
		t.Fatalf("warn-level start log: %v", err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("warn-level logging wrote an info event: %v", err)
	}
	cfg.Set("logging.level", "info")
	if err := recordCLIStart(cfg); err != nil {
		t.Fatalf("info-level start log: %v", err)
	}
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("CLI log stat = (%v, %v), want mode 0600", info, err)
	}
	cfg.Set("logging.keep", "0")
	if err := recordCLIStart(cfg); err == nil {
		t.Fatal("zero logging.keep was accepted")
	}
}

func TestRecordCLIUpdateEventUsesConfiguredRotatingLog(t *testing.T) {
	path := filepath.Join(t.TempDir(), "logs", "events.log")
	cfg := viper.New()
	setCLIDefaults(cfg)
	cfg.Set("logging.file", path)
	cfg.Set("logging.rotate", "daily,128MB")
	cfg.Set("logging.keep", "2")
	if err := recordCLIUpdateEvent(cfg, "cli.update_completed", map[string]string{"new_version": "2.0.0", "old_version": "1.0.0"}); err != nil {
		t.Fatalf("recordCLIUpdateEvent(): %v", err)
	}
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(content), "event=cli.update_completed") || strings.Index(string(content), "new_version") > strings.Index(string(content), "old_version") {
		t.Fatalf("update event log is missing or unordered: %q", content)
	}
}

func TestCLILogRotationUsesTimeAndNoneRetention(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cli.log")
	if err := os.WriteFile(path, []byte("previous week\n"), 0600); err != nil {
		t.Fatal(err)
	}
	lastWeek := time.Now().UTC().AddDate(0, 0, -8)
	if err := os.Chtimes(path, lastWeek, lastWeek); err != nil {
		t.Fatal(err)
	}
	if err := appendCLILog(path, []byte("current week\n"), "weekly,50MB", "none"); err != nil {
		t.Fatalf("appendCLILog(weekly rotation): %v", err)
	}
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(content) != "current week\n" {
		t.Fatalf("active log = %q, want only current week entry", content)
	}
	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != filepath.Base(path) {
		t.Fatalf("keep:none retained rotated logs: %#v", entries)
	}
}
