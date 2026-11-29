package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/spf13/viper"
)

func TestRunTokenRequestPersistsAndClearsPrimaryToken(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path != "/api/v1/server/preferences/tokens/primary" {
			t.Errorf("token request path = %q", r.URL.Path)
			http.NotFound(w, r)
			return
		}
		if r.Method == http.MethodPost {
			_, _ = w.Write([]byte(`{"ok":true,"data":{"owner_token":"new-owner-token"}}`))
			return
		}
		_, _ = w.Write([]byte(`{"ok":true,"data":{}}`))
	}))
	defer server.Close()
	configPath := filepath.Join(t.TempDir(), "client.yml")
	cfg := viper.New()
	cfg.SetConfigFile(configPath)
	cfg.SetConfigPermissions(0600)
	cfg.Set("output.format", "json")
	cfg.Set("output.color", "no")
	client := newAPIClient(server.URL, "v1", "old-owner-token", time.Second, 0, 0)
	if err := runTokenRequest(context.Background(), client, http.MethodPost, "/server/preferences/tokens/primary", nil, cfg, "en", true, false); err != nil {
		t.Fatalf("issue primary token: %v", err)
	}
	if client.token != "new-owner-token" || cfg.GetString("auth.token") != "new-owner-token" {
		t.Fatalf("issued token not saved to client and config: client=%q config=%q", client.token, cfg.GetString("auth.token"))
	}
	info, err := os.Stat(configPath)
	if err != nil {
		t.Fatalf("token configuration was not written: %v", err)
	}
	if info.Mode().Perm() != 0600 {
		t.Fatalf("token configuration permissions = %o, want 600", info.Mode().Perm())
	}
	if err := runTokenRequest(context.Background(), client, http.MethodDelete, "/server/preferences/tokens/primary", nil, cfg, "en", false, true); err != nil {
		t.Fatalf("revoke primary token: %v", err)
	}
	if client.token != "" || cfg.GetString("auth.token") != "" {
		t.Fatalf("revoked token remains configured: client=%q config=%q", client.token, cfg.GetString("auth.token"))
	}
}

func TestRunTokenRequestPreservesAPIErrorStatus(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"ok":false,"error":"FORBIDDEN","message":"owner access required"}`))
	}))
	defer server.Close()
	client := newAPIClient(server.URL, "v1", "linked-token", time.Second, 0, 0)
	err := runTokenRequest(context.Background(), client, http.MethodGet, "/server/preferences/tokens", nil, viper.New(), "en", false, false)
	commandErr, ok := err.(*commandError)
	if !ok || commandErr.code != 77 || commandErr.message != "owner access required" {
		t.Fatalf("token API error = %#v; want the CLI's authentication error code and API message", err)
	}
}
