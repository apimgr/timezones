package server

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/apimgr/timezones/src/blocklist"
)

func TestBlocklistMiddlewareBlocksIPAndAllowsConfiguredIP(t *testing.T) {
	directory := t.TempDir()
	if err := os.WriteFile(filepath.Join(directory, blocklist.BuiltinID+".txt"), []byte("203.0.113.9\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(directory, blocklist.BuiltinID+".last_updated"), []byte(time.Now().UTC().Format(time.RFC3339)), 0600); err != nil {
		t.Fatal(err)
	}
	manager, err := blocklist.New(directory, blocklist.Config{Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	s := newHealthyTestServer(t)
	s.SetBlocklists(manager)

	blocked := httptest.NewRequest(http.MethodGet, "/server/healthz", nil)
	blocked.RemoteAddr = "203.0.113.9:3000"
	blockedRecorder := httptest.NewRecorder()
	serveTestRequest(s, blockedRecorder, blocked)
	if blockedRecorder.Code != http.StatusForbidden {
		t.Fatalf("blocked IP status = %d, want 403", blockedRecorder.Code)
	}

	allowlist := map[string]any{"cidr": "203.0.113.9/32"}
	security, _ := s.config.Values["server"].(map[string]any)
	securityValues, _ := security["security"].(map[string]any)
	securityValues["allowlist"] = []any{allowlist}
	allowed := httptest.NewRequest(http.MethodGet, "/server/healthz", nil)
	allowed.RemoteAddr = "203.0.113.9:3000"
	allowedRecorder := httptest.NewRecorder()
	serveTestRequest(s, allowedRecorder, allowed)
	if allowedRecorder.Code != http.StatusOK {
		t.Fatalf("allowlisted IP status = %d, want 200", allowedRecorder.Code)
	}
}

func TestRequestBlocklistTargetsAndRestoresRequestBody(t *testing.T) {
	body := `{"email":"user@blocked.example","webhook_url":"https://safe.example/hook"}`
	request := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	email, targets := requestBlocklistTargets(request)
	if email != "user@blocked.example" || len(targets) != 1 || targets[0] != "https://safe.example/hook" {
		t.Fatalf("targets = email %q, urls %#v", email, targets)
	}
	remaining, err := io.ReadAll(request.Body)
	if err != nil || string(remaining) != body {
		t.Fatalf("request body after inspection = %q, %v", remaining, err)
	}
}

func TestPermanentBlockedIPsApplyWithoutExternalBlocklistManager(t *testing.T) {
	s := newHealthyTestServer(t)
	serverValues := s.config.Values["server"].(map[string]any)
	securityValues := serverValues["security"].(map[string]any)
	securityValues["blocked_ips"] = []any{map[string]any{"cidr": "203.0.113.12", "description": "operator block"}}
	request := httptest.NewRequest(http.MethodGet, "/server/healthz", nil)
	request.RemoteAddr = "203.0.113.12:3000"
	recorder := httptest.NewRecorder()
	serveTestRequest(s, recorder, request)
	if recorder.Code != http.StatusForbidden {
		t.Fatalf("permanent IP block status = %d, want 403", recorder.Code)
	}

	securityValues["allowlist"] = []any{map[string]any{"cidr": "203.0.113.12/32"}}
	request = httptest.NewRequest(http.MethodGet, "/server/healthz", nil)
	request.RemoteAddr = "203.0.113.12:3000"
	recorder = httptest.NewRecorder()
	serveTestRequest(s, recorder, request)
	if recorder.Code != http.StatusOK {
		t.Fatalf("allowlisted permanent-block overlap status = %d, want 200", recorder.Code)
	}
}
