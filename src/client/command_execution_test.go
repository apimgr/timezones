package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/spf13/viper"
)

func TestSearchCommandUsesServerAndPrintsJSON(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("TIMEZONES_SERVER_PRIMARY", "")
	var requestPath, query string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requestPath = r.URL.Path
		query = r.URL.Query().Get("q")
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "data": []map[string]any{{"value": "New York"}}})
	}))
	defer server.Close()
	configPath := filepath.Join(home, "profile.yml")
	root := newRootCommand()
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	previousStdout := os.Stdout
	os.Stdout = writer
	root.SetArgs([]string{"--config", configPath, "--server", server.URL, "--output", "json", "--color", "no", "search", "New", "York"})
	commandErr := root.Execute()
	_ = writer.Close()
	os.Stdout = previousStdout
	if commandErr != nil {
		t.Fatalf("search command: %v", commandErr)
	}
	var outputBytes strings.Builder
	if _, err := io.Copy(&outputBytes, reader); err != nil {
		t.Fatal(err)
	}
	if requestPath != "/api/v1/timezones/search" || query != "New York" {
		t.Fatalf("server request = %q q=%q", requestPath, query)
	}
	if !strings.Contains(outputBytes.String(), "New York") {
		t.Fatalf("search output = %q", outputBytes.String())
	}
	info, err := os.Stat(configPath)
	if err != nil {
		t.Fatalf("CLI config was not saved: %v", err)
	}
	if info.Mode().Perm() != 0600 {
		t.Fatalf("CLI config mode = %o, want 600", info.Mode().Perm())
	}
}

func TestSetupValidatesTokenAfterAnonymousConnectionAndShowsServerInfo(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	var tokenCalls, anonymousCalls int
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/server/auth/check" {
			tokenCalls++
			if r.Header.Get("Authorization") != "Bearer invalid-token" {
				t.Errorf("auth check header = %q", r.Header.Get("Authorization"))
			}
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"ok":false,"error":"UNAUTHORIZED","message":"invalid"}`))
			return
		}
		if r.Header.Get("Authorization") != "" {
			t.Errorf("anonymous setup request carried a token: %q", r.Header.Get("Authorization"))
		}
		anonymousCalls++
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/api/v1/" || r.URL.Path == "/api/v1" {
			_, _ = w.Write([]byte(`{"ok":true,"data":{"name":"Timezones API","version":"1.2.3"}}`))
			return
		}
		_, _ = w.Write([]byte(`{"ok":true,"data":{"value":"UTC"}}`))
	}))
	defer server.Close()
	cfg := viper.New()
	cfg.Set("server.api_version", "v1")
	cfg.Set("server.timeout", time.Second.String())
	cfg.Set("server.retry", 0)
	cfg.Set("server.retry_delay", "0s")
	cfg.Set("cache.enabled", false)
	cfg.Set("cache.ttl", "5m")
	cfg.Set("cache.max_size", "1MB")
	result, ok := testTUIServer(server.URL, cfg, "en", "invalid-token")().(tuiConnectResult)
	if !ok || result.err == nil || !strings.Contains(result.err.Error(), cliText("en", "setup_invalid_token")) {
		t.Fatalf("setup result = %#v, valid=%t; want invalid-token error", result, ok)
	}
	if tokenCalls != 1 || anonymousCalls != 2 {
		t.Fatalf("setup calls: auth=%d anonymous=%d, want 1 and 2", tokenCalls, anonymousCalls)
	}
}

func TestSetupResultIncludesServerNameAndVersion(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/api/v1/" || r.URL.Path == "/api/v1" {
			_, _ = w.Write([]byte(`{"ok":true,"data":{"name":"Timezones API","version":"1.2.3"}}`))
			return
		}
		_, _ = w.Write([]byte(`{"ok":true,"data":{"value":"UTC"}}`))
	}))
	defer server.Close()
	cfg := viper.New()
	cfg.Set("server.api_version", "v1")
	cfg.Set("server.retry", 0)
	cfg.Set("server.retry_delay", "0s")
	cfg.Set("cache.enabled", false)
	cfg.Set("cache.ttl", "5m")
	cfg.Set("cache.max_size", "1MB")
	result, ok := testTUIServer(server.URL, cfg, "en")().(tuiConnectResult)
	if !ok || result.err != nil {
		t.Fatalf("setup result = %#v, valid=%t", result, ok)
	}
	if result.serverName != "Timezones API" || result.version != "1.2.3" {
		t.Fatalf("server identity = %q %q", result.serverName, result.version)
	}
}

func TestCommandsRejectMissingArgumentsBeforeRequest(t *testing.T) {
	for _, command := range []string{"search", "get", "current", "utc", "offset", "abbr", "value"} {
		t.Run(command, func(t *testing.T) {
			root := newRootCommand()
			root.SetArgs([]string{"--config", filepath.Join(t.TempDir(), "cli.yml"), "--server", "http://127.0.0.1:1", command})
			err := root.Execute()
			if err == nil || !strings.Contains(err.Error(), cliText("en", "argument_required")) {
				t.Fatalf("command error = %v, want missing argument", err)
			}
		})
	}
}
