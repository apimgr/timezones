package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/apimgr/timezones/src/geoip"
)

func TestGeoIPMiddlewareFailsOpenWithoutCountryData(t *testing.T) {
	server := newTestServer(t)
	database, err := geoip.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	server.SetGeoIP(database)
	server.config.Values["server"].(map[string]any)["geoip"] = map[string]any{
		"enabled": true, "deny_countries": []any{"CN"},
	}
	called := false
	handler := server.geoIPMiddleware(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		called = true
		w.WriteHeader(http.StatusNoContent)
	}))
	request := httptest.NewRequest(http.MethodGet, "/", nil)
	request.RemoteAddr = "8.8.8.8:443"
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if !called || response.Code != http.StatusNoContent {
		t.Fatalf("missing GeoIP data blocked request: called=%t status=%d", called, response.Code)
	}
}

func TestGeoIPDefaultsEnabledAndExplicitDisableOmitsHealthChecks(t *testing.T) {
	if !geoIPEnabled(nil) || !geoIPEnabled(map[string]any{"server": map[string]any{"geoip": map[string]any{}}}) {
		t.Fatal("GeoIP must default to enabled when the setting is absent")
	}
	if geoIPEnabled(map[string]any{"server": map[string]any{"geoip": map[string]any{"enabled": false}}}) {
		t.Fatal("explicitly disabled GeoIP reported enabled")
	}

	server := newTestServer(t)
	database, err := geoip.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	server.SetGeoIP(database)
	server.config.Values["server"].(map[string]any)["geoip"] = map[string]any{"enabled": false}
	request := httptest.NewRequest(http.MethodGet, "/api/v1/server/healthz", nil)
	response := httptest.NewRecorder()
	serveTestRequest(server, response, request)
	var body map[string]any
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	features, _ := body["features"].(map[string]any)
	checks, _ := body["checks"].(map[string]any)
	if features["geoip"] != false {
		t.Fatalf("GeoIP feature = %#v, want false", features["geoip"])
	}
	for key := range checks {
		if strings.HasPrefix(key, "geoip_") {
			t.Fatalf("disabled GeoIP dataset %q must be omitted from health checks", key)
		}
	}
}

func TestAllowlistedIPMatchesSingleAddressAndCIDR(t *testing.T) {
	values := map[string]any{"server": map[string]any{"security": map[string]any{
		"allowlist": []any{
			map[string]any{"cidr": "192.0.2.10"},
			map[string]any{"cidr": "2001:db8::/32"},
		},
	}}}
	warn := func(string, ...any) {}
	for _, address := range []string{"192.0.2.10", "2001:db8::1"} {
		if !allowlistedIP(requestIP(address), values, warn) {
			t.Errorf("allowlistedIP(%q) = false", address)
		}
	}
	if allowlistedIP(requestIP("192.0.2.11"), values, warn) {
		t.Fatal("allowlistedIP matched an address outside the configured set")
	}
}
