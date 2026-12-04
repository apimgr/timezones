package database

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
	"time"

	_ "modernc.org/sqlite"
)

func newTestMirror(t *testing.T) (*MirrorEngine, *sql.DB, context.Context) {
	t.Helper()
	ctx := context.Background()
	remote, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	remote.SetMaxOpenConns(1)
	for _, statement := range []string{
		`CREATE TABLE srv_items (id TEXT PRIMARY KEY, value TEXT NOT NULL, updated_at TEXT NOT NULL)`,
		`CREATE TABLE srv_app_secrets (name TEXT PRIMARY KEY, value TEXT NOT NULL, updated_at TEXT NOT NULL)`,
		`INSERT INTO srv_items(id,value,updated_at) VALUES('base','before','2026-01-01T00:00:00Z')`,
		`INSERT INTO srv_app_secrets(name,value,updated_at) VALUES('csrf_token_secret','plaintext-secret','2026-01-01T00:00:00Z')`,
	} {
		if _, err := remote.ExecContext(ctx, statement); err != nil {
			_ = remote.Close()
			t.Fatal(err)
		}
	}
	local, err := sql.Open("sqlite", filepath.Join(t.TempDir(), "cache.db"))
	if err != nil {
		_ = remote.Close()
		t.Fatal(err)
	}
	key := make([]byte, 32)
	for index := range key {
		key[index] = byte(index + 1)
	}
	engine, err := NewMirrorEngine(ctx, MirrorOptions{Remote: remote, Local: local, EncryptionKey: key, SyncInterval: time.Minute, MaxAge: time.Hour})
	if err != nil {
		_ = local.Close()
		_ = remote.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = engine.Close()
		_ = local.Close()
		_ = remote.Close()
	})
	return engine, remote, ctx
}

func TestMirrorBootstrapEncryptsAppSecrets(t *testing.T) {
	engine, _, ctx := newTestMirror(t)
	if got := engine.Status(); got != MirrorOnline {
		t.Fatalf("status = %q, want %q", got, MirrorOnline)
	}
	var stored string
	if err := engine.local.QueryRowContext(ctx, "SELECT value FROM srv_app_secrets WHERE name='csrf_token_secret'").Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if stored == "plaintext-secret" || len(stored) < len("enc:v1:") || stored[:len("enc:v1:")] != "enc:v1:" {
		t.Fatalf("mirror secret was not encrypted: %q", stored)
	}
	plain, err := engine.DecryptSecretValue(stored)
	if err != nil {
		t.Fatal(err)
	}
	if plain != "plaintext-secret" {
		t.Fatalf("decrypted mirror secret = %q, want plaintext-secret", plain)
	}
}

func TestMirrorDegradedWriteJournalsAndReplays(t *testing.T) {
	engine, remote, ctx := newTestMirror(t)
	engine.MarkDegraded(errors.New("remote unavailable"))
	if err := engine.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "INSERT INTO srv_items(id,value,updated_at) VALUES('offline','saved','2026-02-01T00:00:00Z')")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if count, err := engine.JournalCount(ctx); err != nil || count != 1 {
		t.Fatalf("journal count = %d, err=%v; want 1", count, err)
	}
	if err := engine.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	var value string
	if err := remote.QueryRowContext(ctx, "SELECT value FROM srv_items WHERE id='offline'").Scan(&value); err != nil {
		t.Fatal(err)
	}
	if value != "saved" {
		t.Fatalf("replayed value = %q, want saved", value)
	}
	if count, err := engine.JournalCount(ctx); err != nil || count != 0 {
		t.Fatalf("journal count after replay = %d, err=%v; want 0", count, err)
	}
	if got := engine.Status(); got != MirrorOnline {
		t.Fatalf("status after replay = %q, want %q", got, MirrorOnline)
	}
}

func TestMirrorConflictKeepsRemoteRow(t *testing.T) {
	engine, remote, ctx := newTestMirror(t)
	engine.MarkDegraded(errors.New("remote unavailable"))
	if err := engine.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "UPDATE srv_items SET value='local',updated_at='2026-03-01T00:00:00Z' WHERE id='base'")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := remote.ExecContext(ctx, "UPDATE srv_items SET value='remote',updated_at='2026-03-02T00:00:00Z' WHERE id='base'"); err != nil {
		t.Fatal(err)
	}
	if err := engine.Reconcile(ctx); err != nil {
		t.Fatal(err)
	}
	var value string
	if err := remote.QueryRowContext(ctx, "SELECT value FROM srv_items WHERE id='base'").Scan(&value); err != nil {
		t.Fatal(err)
	}
	if value != "remote" {
		t.Fatalf("conflicting replay replaced remote value with %q", value)
	}
}

func TestMirrorSecretWritesAreRefusedWhileDegraded(t *testing.T) {
	engine, _, ctx := newTestMirror(t)
	engine.MarkDegraded(errors.New("remote unavailable"))
	err := engine.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "UPDATE srv_app_secrets SET value='rotated',updated_at='2026-02-01T00:00:00Z' WHERE name='csrf_token_secret'")
		return err
	})
	if err == nil {
		t.Fatal("degraded secret write unexpectedly succeeded")
	}
}

func TestMirrorWriteGateRejectsWritesDuringFullSync(t *testing.T) {
	engine, _, ctx := newTestMirror(t)
	engine.setWriteGate(true)
	err := engine.Write(ctx, func(*sql.Tx) error { return nil })
	if !errors.Is(err, ErrMirrorSyncing) {
		t.Fatalf("write error = %v, want ErrMirrorSyncing", err)
	}
}
