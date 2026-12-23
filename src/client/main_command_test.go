package main

import (
	"errors"
	"fmt"
	"strings"
	"testing"
)

func TestRootVersionFlagPrintsBuildMetadata(t *testing.T) {
	root := newRootCommand()
	root.SetArgs([]string{"--version"})
	output, err := captureShellOutput(t, root.Execute)
	if err != nil {
		t.Fatalf("Execute() error = %v", err)
	}
	if !strings.Contains(output, Version+" ("+CommitID+")") {
		t.Fatalf("version output %q does not include build metadata", output)
	}
}

func TestAsCommandErrorFindsWrappedErrors(t *testing.T) {
	want := &commandError{code: 78, message: "invalid configuration"}
	var got *commandError
	if !asCommandError(fmt.Errorf("outer: %w", fmt.Errorf("inner: %w", want)), &got) || got != want {
		t.Fatalf("wrapped command error = %#v, want %#v", got, want)
	}
	got = nil
	if asCommandError(errors.New("ordinary error"), &got) || got != nil {
		t.Fatalf("ordinary error was classified as command error: %#v", got)
	}
	if asCommandError(nil, &got) {
		t.Fatal("nil error was classified as command error")
	}
}

func TestUnavailableGUIReportsLocalizedError(t *testing.T) {
	if guiSupported() {
		t.Fatal("GUI support reported available in a non-GUI build")
	}
	if err := launchGUI(nil, nil, "en"); err == nil || err.Error() != cliText("en", "gui_unavailable") {
		t.Fatalf("launchGUI error = %v", err)
	}
	if _, err := interactiveMode("invalid", "en"); err == nil || err.Error() == "" {
		t.Fatalf("invalid interactive mode error = %v", err)
	}
}

func TestCacheConfigurationErrorMessage(t *testing.T) {
	if got, want := errInvalidCacheConfig.Error(), "cache.ttl and cache.max_size must be positive values"; got != want {
		t.Fatalf("cache configuration error = %q, want %q", got, want)
	}
}
