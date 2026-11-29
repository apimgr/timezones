//go:build linux

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLinuxAutostartEntryIsPerUserAndRemovable(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	if err := setStartAutomaticallyOnLogin(true); err != nil {
		t.Fatal(err)
	}
	if !startAutomaticallyOnLoginEnabled() {
		t.Fatal("autostart entry was not detected after enabling")
	}
	entry, err := os.ReadFile(filepath.Join(home, ".config", "autostart", projectName+"-cli.desktop"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(entry), "\nExec=\"") || strings.Contains(string(entry), "--server") {
		t.Fatalf("autostart entry does not launch the absolute binary with no arguments: %q", entry)
	}
	if err := setStartAutomaticallyOnLogin(false); err != nil {
		t.Fatal(err)
	}
	if startAutomaticallyOnLoginEnabled() {
		t.Fatal("autostart entry remained after disabling")
	}
}
