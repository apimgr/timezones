package app

import (
	"os"
	"path/filepath"
	"testing"
)

func TestEnsureDirectoryCreatesTraversableParent(t *testing.T) {
	path := filepath.Join(t.TempDir(), "data", "log", "timezones")
	if err := ensureDirectory(path, 0755, 0755); err != nil {
		t.Fatalf("ensure directory: %v", err)
	}
	for _, entry := range []struct {
		path string
		mode os.FileMode
	}{{filepath.Dir(path), 0755}, {path, 0755}} {
		info, err := os.Stat(entry.path)
		if err != nil {
			t.Fatalf("stat %s: %v", entry.path, err)
		}
		if mode := info.Mode().Perm(); mode != entry.mode {
			t.Errorf("%s mode = %#o, want %#o", entry.path, mode, entry.mode)
		}
	}
}

func TestEnsureDirectoryPreservesPrivateParent(t *testing.T) {
	parent := filepath.Join(t.TempDir(), "data", "tor")
	if err := os.MkdirAll(parent, 0700); err != nil {
		t.Fatalf("create private parent: %v", err)
	}
	if err := os.Chmod(parent, 0700); err != nil {
		t.Fatalf("secure private parent: %v", err)
	}
	if err := ensureDirectory(filepath.Join(parent, "site"), 0700, 0755); err != nil {
		t.Fatalf("ensure private child: %v", err)
	}
	info, err := os.Stat(parent)
	if err != nil {
		t.Fatalf("stat private parent: %v", err)
	}
	if mode := info.Mode().Perm(); mode != 0700 {
		t.Fatalf("private parent mode = %#o, want 0700", mode)
	}
}
