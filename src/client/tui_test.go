package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/spf13/viper"
)

func TestTUIModelWindowAndNavigation(t *testing.T) {
	model := newTUIModel(nil, viper.New(), "en")
	resized, command := model.Update(tea.WindowSizeMsg{Width: 10, Height: 2})
	if command != nil {
		t.Fatal("window resize unexpectedly scheduled a command")
	}
	model = resized.(tuiModel)
	if model.width != 20 || model.height != 5 || model.viewport.Width != 16 || model.viewport.Height != 1 {
		t.Fatalf("small terminal dimensions were not clamped: %#v", model)
	}
	model.needsURL = false
	model.menu = true
	updated, _ := model.Update(tea.KeyMsg{Type: tea.KeyDown})
	model = updated.(tuiModel)
	if model.selected != 1 {
		t.Fatalf("down selected %d; want 1", model.selected)
	}
	updated, _ = model.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{'?'}})
	model = updated.(tuiModel)
	if !model.help {
		t.Fatal("help key did not enable menu help")
	}
	updated, _ = model.Update(tea.KeyMsg{Type: tea.KeyEnter})
	model = updated.(tuiModel)
	if model.menu || model.command != tuiViewInventory()[1].name {
		t.Fatalf("menu enter did not select a command: %#v", model)
	}
	updated, _ = model.Update(tea.KeyMsg{Type: tea.KeyEscape})
	model = updated.(tuiModel)
	if !model.menu || model.command != "" {
		t.Fatalf("escape did not return to the menu: %#v", model)
	}
	view := model.View()
	if !strings.Contains(view, cliText("en", "tui_menu_title")) || !strings.Contains(view, cliText("en", "tui_menu_help")) {
		t.Fatalf("menu view omitted title or help: %q", view)
	}
}

func TestTUIHeaderUsesSharedCLIStartupBanner(t *testing.T) {
	cfg := viper.New()
	cfg.Set("output.emoji", true)
	cfg.Set("output.color", "off")
	client := newAPIClient("https://timezones.example", "v1", "", time.Second, 0, 0)
	model := newTUIModel(client, cfg, "en")
	view := model.View()
	for _, line := range []string{filepath.Base(os.Args[0]) + " · " + Version, "Server: https://timezones.example"} {
		if !strings.Contains(view, line) {
			t.Errorf("TUI header omitted shared banner line %q: %q", line, view)
		}
	}
}

func TestTUIModelSetupAndResultMessages(t *testing.T) {
	model := newTUIModel(nil, viper.New(), "en")
	model.needsURL = true
	model.input.SetValue("not a URL")
	updated, command := model.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if command != nil {
		t.Fatal("invalid setup URL unexpectedly scheduled a request")
	}
	model = updated.(tuiModel)
	if model.status != cliText("en", "tui_setup_invalid_url") || model.loading {
		t.Fatalf("invalid setup URL state = %#v", model)
	}
	model.loading = true
	updated, command = model.Update(tuiResult{err: errTUITestResult{}})
	if command != nil {
		t.Fatal("error result unexpectedly scheduled a command")
	}
	model = updated.(tuiModel)
	if model.loading || model.status != "test result error" {
		t.Fatalf("error result state = %#v", model)
	}
	view := model.View()
	if !strings.Contains(view, cliText("en", "tui_server_prompt")) || !strings.Contains(view, "test result error") {
		t.Fatalf("setup view omitted prompt or status: %q", view)
	}
}

func TestTUISetupPersistenceOptionsToggle(t *testing.T) {
	model := newTUIModel(nil, viper.New(), "en")
	model.needsURL = true
	updated, _ := model.Update(tea.KeyMsg{Type: tea.KeyCtrlS})
	model = updated.(tuiModel)
	if model.saveConfig {
		t.Fatal("Ctrl+S did not turn off saving to configuration")
	}
	updated, _ = model.Update(tea.KeyMsg{Type: tea.KeyCtrlD})
	model = updated.(tuiModel)
	if !model.setDefault {
		t.Fatal("Ctrl+D did not enable the default server option")
	}
	if view := model.View(); !strings.Contains(view, "(Ctrl+S)") || !strings.Contains(view, "(Ctrl+D)") {
		t.Fatalf("setup view omitted persistence shortcuts: %q", view)
	}
}

type errTUITestResult struct{}

func (errTUITestResult) Error() string { return "test result error" }

func TestTUIRequestCommandsUseExpectedAPIEndpoints(t *testing.T) {
	tests := []struct {
		input, method, path, query string
	}{
		{"New York", http.MethodGet, "/api/v1/timezones/search", "limit=20&q=New+York"},
		{"list", http.MethodGet, "/api/v1/timezones", "limit=20&page=1"},
		{"list --page 3 --utc-offset -5 --isdst false --limit 50", http.MethodGet, "/api/v1/timezones", "isdst=false&limit=50&offset=-5&page=3"},
		{"random", http.MethodGet, "/api/v1/timezones/random", ""},
		{"stats", http.MethodGet, "/api/v1/stats", ""},
		{"count", http.MethodGet, "/api/v1/count", ""},
		{"get America/New_York", http.MethodGet, "/api/v1/timezones/utc/America%2FNew_York", ""},
		{"utc America/New_York", http.MethodGet, "/api/v1/timezones/utc/America%2FNew_York", ""},
		{"current Asia/Tokyo", http.MethodGet, "/api/v1/timezones/current/Asia%2FTokyo", ""},
		{"offset -5", http.MethodGet, "/api/v1/timezones/offset/-5", ""},
		{"abbr EST", http.MethodGet, "/api/v1/timezones/abbr/EST", ""},
		{"value New York", http.MethodGet, "/api/v1/timezones/value/New%20York", ""},
	}
	for _, test := range tests {
		t.Run(test.input, func(t *testing.T) {
			var method, path, query string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				method, path, query = r.Method, r.URL.EscapedPath(), r.URL.RawQuery
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"ok":true,"data":[]}`))
			}))
			defer server.Close()
			client := newAPIClient(server.URL, "v1", "owner-token", time.Second, 0, 0)
			result, ok := runTUIRequest(client, test.input, "en")().(tuiResult)
			if !ok || result.err != nil {
				t.Fatalf("TUI request result = %#v, valid=%t", result, ok)
			}
			if method != test.method || path != test.path || query != test.query {
				t.Fatalf("request = %s %s?%s, want %s %s?%s", method, path, query, test.method, test.path, test.query)
			}
		})
	}
}

func TestTUIListRejectsInvalidOptions(t *testing.T) {
	for _, input := range []string{"list --page 0", "list --limit nope", "list --unknown value", "list --isdst sometimes"} {
		t.Run(input, func(t *testing.T) {
			result, ok := runTUIRequest(nil, input, "en")().(tuiResult)
			if !ok || result.err == nil || result.err.Error() != cliText("en", "tui_list_invalid") {
				t.Fatalf("request result = %#v, valid=%t; expected list-option validation error", result, ok)
			}
		})
	}
}

func TestTUITokenRequestLifecycleAndValidation(t *testing.T) {
	tests := []struct {
		input, method, path string
		save, clear         bool
		valid               bool
	}{
		{"token list", http.MethodGet, "/server/preferences/tokens", false, false, true},
		{"token issue", http.MethodPost, "/server/preferences/tokens/primary", true, false, true},
		{"token create reader expires=24h", http.MethodPost, "/server/preferences/tokens", false, false, true},
		{"token reveal", http.MethodPost, "/server/preferences/tokens/primary/reveal", false, false, true},
		{"token rotate", http.MethodPost, "/server/preferences/tokens/primary/rotate", true, false, true},
		{"token reveal abc123", http.MethodPost, "/server/preferences/tokens/abc123/reveal", false, false, true},
		{"token rotate abc123", http.MethodPost, "/server/preferences/tokens/abc123/rotate", false, false, true},
		{"token rename abc123 Read Only", http.MethodPatch, "/server/preferences/tokens/abc123", false, false, true},
		{"token revoke primary CONFIRM", http.MethodDelete, "/server/preferences/tokens/primary", false, true, true},
		{"token revoke abc123", http.MethodDelete, "/server/preferences/tokens/abc123", false, false, true},
		{"token create", "", "", false, false, false},
		{"token create reader expires=24h extra", "", "", false, false, false},
		{"token reveal abc123 extra", "", "", false, false, false},
		{"token rename abc123", "", "", false, false, false},
		{"token revoke primary", "", "", false, false, false},
		{"token revoke", "", "", false, false, false},
		{"token unknown", "", "", false, false, false},
	}
	for _, test := range tests {
		t.Run(test.input, func(t *testing.T) {
			path, _, method, _, save, clear := tuiTokenRequest(strings.Fields(test.input))
			valid := path != ""
			if valid != test.valid {
				t.Fatalf("token syntax validity = %t, want %t", valid, test.valid)
			}
			if valid && (path != test.path || method != test.method || save != test.save || clear != test.clear) {
				t.Fatalf("token request = %s %s save=%t clear=%t", method, path, save, clear)
			}
		})
	}
	result, ok := runTUIRequest(nil, "token unknown", "en")().(tuiResult)
	if !ok || result.err == nil || result.err.Error() != cliText("en", "token_syntax") {
		t.Fatalf("invalid token request result = %#v, valid=%t", result, ok)
	}
	result, ok = runTUIRequest(nil, "get", "en")().(tuiResult)
	if !ok || result.err == nil || !strings.Contains(result.err.Error(), "get") {
		t.Fatalf("missing argument result = %#v, valid=%t", result, ok)
	}
}

func TestFormatTUIResultsHandlesEmptyInvalidAndLongNames(t *testing.T) {
	if got := formatTUIResults([]byte(`[]`), 80, "en"); got != cliText("en", "tui_no_results") {
		t.Fatalf("empty TUI results = %q", got)
	}
	if got := formatTUIResults([]byte(`invalid`), 80, "en"); got != "invalid" {
		t.Fatalf("invalid TUI results = %q", got)
	}
	raw := []byte(`[ {"value":"America/Very_Long_Example_Timezone_Name","abbr":"TST","offset":-3.5,"utc":["Test/One","Test/Two"]} ]`)
	got := formatTUIResults(raw, 30, "en", true)
	if !strings.Contains(got, "…") || !strings.Contains(got, "TST") || !strings.Contains(got, "UTC-3.50") || !strings.Contains(got, "Test/One, Test/Two") {
		t.Fatalf("formatted TUI result = %q", got)
	}
	got = formatTUIResults(raw, 30, "en", false)
	if strings.Contains(got, "…") || !strings.Contains(got, "...") {
		t.Fatalf("ASCII TUI result did not use ASCII truncation: %q", got)
	}
}

func TestTUIServerSetupAndOptionalTokenValidation(t *testing.T) {
	var rejectToken bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v1/timezones/random":
			_, _ = w.Write([]byte(`{"ok":true,"data":{"value":"UTC"}}`))
		case "/api/v1/":
			_, _ = w.Write([]byte(`{"ok":true,"data":{"name":"Timezones API","version":"1.2.3"}}`))
		case "/api/v1/server/auth/check":
			if rejectToken {
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = w.Write([]byte(`{"ok":false,"error":"UNAUTHORIZED","message":"invalid token"}`))
				return
			}
			_, _ = w.Write([]byte(`{"ok":true,"data":{"kind":"owner"}}`))
		default:
			t.Errorf("unexpected setup request path %q", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	cfg := viper.New()
	cfg.Set("server.api_version", "v1")
	cfg.Set("server.timeout", "1s")
	cfg.Set("server.retry", 0)
	cfg.Set("server.retry_delay", "0s")
	cfg.Set("cache.enabled", false)
	cfg.Set("cache.ttl", "5m")
	cfg.Set("cache.max_size", "1MB")
	result, ok := testTUIServer(server.URL, cfg, "en")().(tuiConnectResult)
	if !ok || result.err != nil || result.serverName != "Timezones API" || result.version != "1.2.3" || result.client == nil {
		t.Fatalf("anonymous TUI setup result = %#v, valid=%t", result, ok)
	}
	result, ok = testTUIServer(server.URL, cfg, "en", "valid-owner-token")().(tuiConnectResult)
	if !ok || result.err != nil || result.tokenKind != "owner" || result.client == nil || result.client.token != "valid-owner-token" || result.token != "valid-owner-token" {
		t.Fatalf("authenticated TUI setup result = %#v, valid=%t", result, ok)
	}
	rejectToken = true
	result, ok = testTUIServer(server.URL, cfg, "en", "invalid-owner-token")().(tuiConnectResult)
	if !ok || result.err == nil || result.err.Error() != cliText("en", "setup_invalid_token") {
		t.Fatalf("invalid token setup result = %#v, valid=%t", result, ok)
	}
}

func TestTUIModelPersistsConnectionAndPrimaryTokenChanges(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "tui.yml")
	cfg := viper.New()
	cfg.SetConfigFile(configPath)
	cfg.SetConfigPermissions(0600)
	cfg.Set("auth.token", "old-token")
	client := newAPIClient("https://timezones.example", "v1", "old-token", time.Second, 0, 0)
	model := newTUIModel(client, cfg, "en")
	model.width = 80
	model.loading = true
	updated, command := model.Update(tuiResult{data: json.RawMessage(`{"owner_token":"new-token"}`), savePrimary: true})
	if command != nil {
		t.Fatal("primary token result unexpectedly scheduled a command")
	}
	model = updated.(tuiModel)
	if model.loading || model.status != cliText("en", "tui_results") || client.token != "new-token" || cfg.GetString("auth.token") != "new-token" {
		t.Fatalf("primary token result state = %#v; client token=%q config token=%q", model, client.token, cfg.GetString("auth.token"))
	}
	updated, _ = model.Update(tuiResult{data: json.RawMessage(`[]`), clearPrimary: true})
	model = updated.(tuiModel)
	if client.token != "" || cfg.GetString("auth.token") != "" {
		t.Fatalf("primary token clear left credentials configured: client=%q config=%q", client.token, cfg.GetString("auth.token"))
	}
	updated, _ = model.Update(tuiConnectResult{
		server: "https://timezones.example", serverName: "Timezones API", version: "1.2.3",
		token: "linked-token", tokenKind: "linked", client: client,
	})
	model = updated.(tuiModel)
	if model.loading || model.needsURL || !model.menu || model.client != client || cfg.GetString("server.primary") != "https://timezones.example" || cfg.GetString("auth.token") != "linked-token" || !strings.Contains(model.status, "linked") {
		t.Fatalf("successful TUI connection state = %#v", model)
	}
}

func TestTUIModelReportsSetupAndPersistenceErrors(t *testing.T) {
	cfg := viper.New()
	cfg.SetConfigFile(filepath.Join(t.TempDir(), "missing", "client.yml"))
	model := newTUIModel(nil, cfg, "en")
	updated, _ := model.Update(tuiConnectResult{err: errTUITestResult{}})
	model = updated.(tuiModel)
	if model.loading || !strings.Contains(model.status, "test result error") {
		t.Fatalf("failed setup state = %#v", model)
	}
	updated, _ = model.Update(tuiConnectResult{server: "https://timezones.example", serverName: "Timezones API", version: "1.2.3"})
	model = updated.(tuiModel)
	if model.loading || !strings.Contains(model.status, "Unable to save the configuration:") {
		t.Fatalf("failed config write status = %q", model.status)
	}
	client := newAPIClient("https://timezones.example", "v1", "old-token", time.Second, 0, 0)
	model = newTUIModel(client, cfg, "en")
	updated, _ = model.Update(tuiResult{data: json.RawMessage(`{"owner_token":"new-token"}`), savePrimary: true})
	model = updated.(tuiModel)
	if client.token != "old-token" || !strings.Contains(model.status, "configuration could not be updated:") {
		t.Fatalf("failed primary token save status = %q, client token=%q", model.status, client.token)
	}
}
