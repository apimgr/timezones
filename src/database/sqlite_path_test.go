package database

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestResolveSQLitePath(t *testing.T) {
	dir := t.TempDir()
	got, err := ResolveSQLitePath("file:///tmp/app%20data/server.db", dir)
	if err != nil {
		t.Fatal(err)
	}
	if got != "/tmp/app data/server.db" {
		t.Fatalf("ResolveSQLitePath() = %q", got)
	}
	relative, err := ResolveSQLitePath("nested/server.db", dir)
	if err != nil {
		t.Fatal(err)
	}
	if relative != filepath.Join(dir, "nested", "server.db") {
		t.Fatalf("relative path = %q", relative)
	}
	for _, raw := range []string{"file:///tmp/server.db?mode=ro", "/tmp/server.db?mode=ro", "file:///tmp/server.db#part"} {
		if _, err := ResolveSQLitePath(raw, dir); err == nil {
			t.Errorf("ResolveSQLitePath(%q) unexpectedly succeeded", raw)
		}
	}
}

func TestOpenSQLiteFollowsDanglingFileSymlink(t *testing.T) {
	dir := t.TempDir()
	targetDir := filepath.Join(dir, "external", "db")
	if err := os.MkdirAll(filepath.Dir(targetDir), 0700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "db", "server.db")
	if err := os.MkdirAll(filepath.Dir(link), 0700); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(targetDir, "server.db")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	store, err := Open(context.Background(), Options{Driver: "sqlite", Path: link})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	linkInfo, err := os.Lstat(link)
	if err != nil {
		t.Fatal(err)
	}
	if linkInfo.Mode()&os.ModeSymlink == 0 {
		t.Fatal("database symlink was replaced")
	}
	targetInfo, err := os.Stat(target)
	if err != nil {
		t.Fatal(err)
	}
	if targetInfo.Mode().Perm() != 0600 {
		t.Fatalf("database target mode = %04o, want 0600", targetInfo.Mode().Perm())
	}
	dirInfo, err := os.Stat(targetDir)
	if err != nil {
		t.Fatal(err)
	}
	if dirInfo.Mode().Perm() != 0700 {
		t.Fatalf("database target directory mode = %04o, want 0700", dirInfo.Mode().Perm())
	}
}

func TestOpenSQLiteFollowsDanglingDirectorySymlink(t *testing.T) {
	dir := t.TempDir()
	linkDir := filepath.Join(dir, "db")
	targetDir := filepath.Join(dir, "external", "db")
	if err := os.Symlink(targetDir, linkDir); err != nil {
		t.Fatal(err)
	}
	store, err := Open(context.Background(), Options{Driver: "sqlite", Path: filepath.Join(linkDir, "server.db")})
	if err != nil {
		t.Fatal(err)
	}
	if err := store.Close(); err != nil {
		t.Fatal(err)
	}
	info, err := os.Lstat(linkDir)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode()&os.ModeSymlink == 0 {
		t.Fatal("database directory symlink was replaced")
	}
	if _, err := os.Stat(filepath.Join(targetDir, "server.db")); err != nil {
		t.Fatal(err)
	}
	dirInfo, err := os.Stat(targetDir)
	if err != nil {
		t.Fatal(err)
	}
	if dirInfo.Mode().Perm() != 0700 {
		t.Fatalf("database target directory mode = %04o, want 0700", dirInfo.Mode().Perm())
	}
}

func TestResolveSQLiteTargetRejectsLinkLoop(t *testing.T) {
	dir := t.TempDir()
	a, b := filepath.Join(dir, "a"), filepath.Join(dir, "b")
	if err := os.Symlink(b, a); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(a, b); err != nil {
		t.Fatal(err)
	}
	_, err := resolveSQLiteTarget(a)
	if err == nil || errors.Is(err, os.ErrNotExist) {
		t.Fatalf("resolveSQLiteTarget() error = %v, want link-loop error", err)
	}
}
