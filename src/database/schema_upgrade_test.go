package database

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"testing"
)

func TestEnsureSchemaUpgradesPreviousReleaseShapeIdempotently(t *testing.T) {
	tempRoot := os.Getenv("TMPDIR")
	if tempRoot == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			t.Fatal(err)
		}
		tempRoot = filepath.Join(home, ".local", "tmp")
	}
	root := filepath.Join(tempRoot, "apimgr", "timezones", "runs")
	if err := os.MkdirAll(root, 0700); err != nil {
		t.Fatal(err)
	}
	dir, err := os.MkdirTemp(root, "timezones-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	db, err := sql.Open("sqlite", filepath.Join(dir, "previous-release.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	previous := []string{
		`CREATE TABLE scheduler_tasks (task_id TEXT PRIMARY KEY, task_name TEXT NOT NULL)`,
		`CREATE TABLE scheduler_history (id INTEGER PRIMARY KEY, task_id TEXT NOT NULL, ran_at INTEGER NOT NULL)`,
		`CREATE TABLE security_reports (tracking_id TEXT PRIMARY KEY, severity TEXT NOT NULL, component TEXT NOT NULL, status TEXT NOT NULL, body_enc BLOB NOT NULL, body_alg TEXT NOT NULL, contact_enc BLOB, credit_pref TEXT NOT NULL, credit_name TEXT, researcher_comment TEXT NOT NULL, disclosure_date DATE, cve_requested BOOLEAN NOT NULL, token_hash TEXT NOT NULL, token_last_used DATE, created_at TEXT NOT NULL, updated_at TEXT NOT NULL, closed_at TEXT)`,
		`INSERT INTO security_reports (tracking_id,severity,component,status,body_enc,body_alg,credit_pref,researcher_comment,cve_requested,token_hash,created_at,updated_at) VALUES ('old-report','low','test','received',x'01','aes-256-gcm','no','',0,'hash','2024-05-01T00:00:00Z','2024-05-01T00:00:00Z')`,
	}
	for _, statement := range previous {
		if _, err := db.Exec(statement); err != nil {
			t.Fatalf("create previous release shape: %v", err)
		}
	}
	store := &Store{writeDB: db, readDB: db, driver: "sqlite"}
	for i := 0; i < 2; i++ {
		if err := store.EnsureSchema(context.Background()); err != nil {
			t.Fatalf("EnsureSchema run %d: %v", i+1, err)
		}
	}
	for table, columns := range map[string][]string{
		"scheduler_tasks":   {"id", "name", "enabled", "schedule", "run_count", "fail_count", "locked_by", "locked_at"},
		"scheduler_history": {"started_at", "finished_at", "status", "duration_ms"},
		"security_reports":  {"id_window"},
	} {
		tx, err := db.BeginTx(context.Background(), nil)
		if err != nil {
			t.Fatal(err)
		}
		for _, column := range columns {
			found, err := hasColumn(context.Background(), tx, table, column)
			if err != nil {
				_ = tx.Rollback()
				t.Fatalf("inspect %s.%s: %v", table, column, err)
			}
			if !found {
				t.Errorf("canonical column %s.%s is missing", table, column)
			}
		}
		if err := tx.Rollback(); err != nil {
			t.Fatal(err)
		}
	}
	var window int64
	if err := db.QueryRow(`SELECT id_window FROM security_reports WHERE tracking_id='old-report'`).Scan(&window); err != nil {
		t.Fatal(err)
	}
	if window != 9922 {
		t.Errorf("migrated id_window = %d, want 9922", window)
	}
	var indexCount int
	if err := db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type='index' AND name='idx_scheduler_history_started'`).Scan(&indexCount); err != nil {
		t.Fatal(err)
	}
	if indexCount != 1 {
		t.Errorf("canonical history index count = %d, want 1", indexCount)
	}
}
