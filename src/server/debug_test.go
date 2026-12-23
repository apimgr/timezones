package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/apimgr/timezones/src/config"
)

func TestDebugHandlersReturnSanitizedDiagnostics(t *testing.T) {
	s := newTestServer(t)
	cfg := config.DefaultConfig()
	databaseURL := (&url.URL{Scheme: "postgres", User: url.UserPassword("reader", "fixture-password"), Host: "db.example.test", Path: "/timezones"}).String()
	cfg.Values = map[string]any{
		"server": map[string]any{
			"token":    "operator-secret",
			"database": map[string]any{"url": databaseURL},
		},
		"public": "visible",
	}
	s.SetConfig(cfg)

	configResponse := httptest.NewRecorder()
	s.handleDebugConfig(configResponse, httptest.NewRequest("GET", "/debug/config", nil))
	if strings.Contains(configResponse.Body.String(), "operator-secret") || strings.Contains(configResponse.Body.String(), "fixture-password") || !strings.Contains(configResponse.Body.String(), "********") || !strings.Contains(configResponse.Body.String(), "visible") {
		t.Fatalf("debug config was not sanitized: %s", configResponse.Body)
	}

	varsResponse := httptest.NewRecorder()
	s.handleDebugVars(varsResponse, httptest.NewRequest("GET", "/debug/vars", nil))
	var variables map[string]any
	if err := json.Unmarshal(varsResponse.Body.Bytes(), &variables); err != nil {
		t.Fatalf("decode debug vars: %v", err)
	}
	if cmdline, ok := variables["cmdline"].([]any); !ok || len(cmdline) != 1 || cmdline[0] != debugBinaryName() {
		t.Fatalf("debug vars command line = %#v", variables["cmdline"])
	}

	routesResponse := httptest.NewRecorder()
	s.handleDebugRoutes(routesResponse, httptest.NewRequest("GET", "/debug/routes", nil))
	if !strings.Contains(routesResponse.Body.String(), `"count"`) || !strings.Contains(routesResponse.Body.String(), `"/server/healthz"`) {
		t.Fatalf("debug route inventory is incomplete: %s", routesResponse.Body)
	}

	cacheResponse := httptest.NewRecorder()
	s.handleDebugCache(cacheResponse, httptest.NewRequest("GET", "/debug/cache", nil))
	if !strings.Contains(cacheResponse.Body.String(), `"enabled":false`) {
		t.Fatalf("disabled cache status = %s", cacheResponse.Body)
	}

	for name, handler := range map[string]http.HandlerFunc{
		"memory":     s.handleDebugMemory,
		"goroutines": s.handleDebugGoroutines,
	} {
		t.Run(name, func(t *testing.T) {
			response := httptest.NewRecorder()
			handler(response, httptest.NewRequest("GET", "/debug/"+name, nil))
			if response.Code != 200 || response.Body.Len() == 0 {
				t.Fatalf("debug %s response = %d %q", name, response.Code, response.Body.String())
			}
		})
	}
}

func TestDebugComponentGalleryRendersThemeDirectionAndSizes(t *testing.T) {
	s := newTestServer(t)
	response := httptest.NewRecorder()
	s.handleDebugComponents(response, httptest.NewRequest(http.MethodGet, "/debug/components", nil))
	if response.Code != http.StatusOK {
		t.Fatalf("component gallery status = %d, body=%s", response.Code, response.Body.String())
	}
	body := response.Body.String()
	for _, expected := range []string{
		`data-theme="light" dir="ltr"`,
		`data-theme="light" dir="rtl"`,
		`data-theme="dark" dir="ltr"`,
		`data-theme="dark" dir="rtl"`,
		`class="btn btn-primary btn-xl"`,
		`class="input input-sm"`,
		`aria-invalid="true"`,
		`aria-busy="true"`,
	} {
		if !strings.Contains(body, expected) {
			t.Errorf("component gallery is missing %q", expected)
		}
	}
}

func TestDebugOperatorAuthenticationAndUnavailableServices(t *testing.T) {
	s := newTestServer(t)
	s.SetDatabase(nil)
	cfg := config.DefaultConfig()
	cfg.Values = map[string]any{"server": map[string]any{"token": "operator-test-secret"}}
	s.SetConfig(cfg)
	next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(204) })
	handler := s.requireOperatorToken(next)
	for _, test := range []struct {
		name          string
		authorization string
		status        int
	}{
		{name: "missing", status: 401},
		{name: "wrong", authorization: "Bearer wrong", status: 401},
		{name: "operator", authorization: "Bearer operator-test-secret", status: 204},
	} {
		t.Run(test.name, func(t *testing.T) {
			request := httptest.NewRequest("GET", "/debug/config", nil)
			request.Header.Set("Authorization", test.authorization)
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			if response.Code != test.status {
				t.Fatalf("operator status = %d, want %d", response.Code, test.status)
			}
		})
	}

	for name, handler := range map[string]http.HandlerFunc{
		"database":  s.handleDebugDB,
		"scheduler": s.handleDebugScheduler,
	} {
		response := httptest.NewRecorder()
		handler(response, httptest.NewRequest("GET", "/debug/"+name, nil))
		if response.Code != 503 {
			t.Errorf("debug %s status = %d, want 503", name, response.Code)
		}
	}
}
