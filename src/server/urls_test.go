package server

import (
	"context"
	"crypto/tls"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/apimgr/timezones/src/config"
)

func TestBuildURLUsesRequestAndDomainResolution(t *testing.T) {
	t.Setenv("DOMAIN", "primary.example,api.primary.example")
	cfg := config.DefaultConfig()
	cfg.Server.FQDN = "stale.example"
	server := New(nil, cfg, "127.0.0.1", "8080", "test", "", "")

	request := httptest.NewRequest("GET", "http://attacker.example/path", nil)
	request.Host = "attacker.example:8443"
	if got := server.buildURL(request, "/server/security"); got != "http://primary.example:8443/server/security" {
		t.Fatalf("untrusted host URL = %q, want configured domain with request port", got)
	}

	request.Host = "api.primary.example:9443"
	if got := server.buildURL(request, "/server/security"); got != "http://api.primary.example:9443/server/security" {
		t.Fatalf("allowed request host URL = %q", got)
	}
}

func TestResolveStartupURLsUsesResolvedHostAndListenerScheme(t *testing.T) {
	t.Setenv("DOMAIN", "primary.example,api.primary.example")
	got := ResolveStartupURLs([]string{"8080", "443"}, []bool{false, true}, "/gateway")
	want := []string{"http://primary.example:8080/gateway", "https://primary.example/gateway"}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("startup URLs = %v, want %v", got, want)
	}
	t.Setenv("DOMAIN", "2001:db8::1")
	got = ResolveStartupURLs([]string{"8443"}, []bool{true}, "/")
	if len(got) != 1 || got[0] != "https://[2001:db8::1]:8443" {
		t.Fatalf("IPv6 startup URL = %v", got)
	}
}

func TestBuildURLUsesTrustedProxyHeaders(t *testing.T) {
	t.Setenv("DOMAIN", "")
	server := New(nil, config.DefaultConfig(), "127.0.0.1", "8080", "test", "", "")
	request := httptest.NewRequest("GET", "http://internal.example/path", nil)
	request.Host = "internal.example"
	request.Header.Set("X-Forwarded-Host", "public.example")
	request.Header.Set("X-Forwarded-Proto", "https")
	request.Header.Set("X-Forwarded-Port", "443")
	request.Header.Set("X-Forwarded-Prefix", "/gateway")
	request = request.WithContext(context.WithValue(request.Context(), trustedProxyContextKey{}, true))
	if got := server.buildURL(request, "/server/security"); got != "https://public.example/gateway/server/security" {
		t.Fatalf("trusted proxy URL = %q", got)
	}
}

func TestTrustedProxyHostsBecomeLearnedAfterPerHostThreshold(t *testing.T) {
	t.Setenv("DOMAIN", "")
	cfg := config.DefaultConfig()
	server := New(nil, cfg, "127.0.0.1", "8080", "test", "", "")
	request := httptest.NewRequest("GET", "http://internal.example/path", nil)
	request.Header.Set("X-Forwarded-Proto", "https")
	request = request.WithContext(context.WithValue(request.Context(), trustedProxyContextKey{}, true))
	for _, host := range []string{"example.com", "www.example.com"} {
		request.Header.Set("X-Forwarded-Host", host)
		for range 3 {
			server.buildURL(request, "/")
		}
	}
	if got := server.GetBaseDomain(); got != "example.com" {
		t.Fatalf("learned base domain = %q, want example.com", got)
	}
	if got := server.GetWildcardDomain(); got != "*.example.com" {
		t.Fatalf("learned wildcard = %q, want *.example.com", got)
	}
	if got := len(server.learnedURLOrigins()); got != 2 {
		t.Fatalf("learned origins = %d, want 2", got)
	}
	cfg.WebSecurity.CORS = "remote"
	server.SetConfig(cfg)
	corsRequest := httptest.NewRequest("GET", "/api/v1/timezones", nil)
	corsRequest.Header.Set("Origin", "https://example.com")
	corsResponse := httptest.NewRecorder()
	server.corsMiddleware(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})).ServeHTTP(corsResponse, corsRequest)
	if got := corsResponse.Header().Get("Access-Control-Allow-Origin"); got != "https://example.com" {
		t.Fatalf("learned CORS origin = %q", got)
	}
	if got := corsResponse.Header().Get("Access-Control-Allow-Credentials"); got != "true" {
		t.Fatalf("learned CORS credentials = %q", got)
	}
}

func TestNormalizeDomainEntry(t *testing.T) {
	for _, test := range []struct{ input, want string }{
		{"https://MyApp.com:8443/path?q=1", "myapp.com"},
		{"myapp.com.", "myapp.com"},
		{"ftp://myapp.com", ""},
		{"user@myapp.com", ""},
	} {
		if got := NormalizeDomainEntry(test.input); got != test.want {
			t.Errorf("NormalizeDomainEntry(%q) = %q, want %q", test.input, got, test.want)
		}
	}
}

func TestBuildURLUsesRuntimeOverlayIdentitiesAndHTTP(t *testing.T) {
	t.Setenv("DOMAIN", "clearnet.example")
	dataDir := clientUpdateTempDir(t)
	if err := os.MkdirAll(filepath.Join(dataDir, "tor", "site"), 0700); err != nil {
		t.Fatal(err)
	}
	onion := strings.Repeat("a", 56) + ".onion"
	if err := os.WriteFile(filepath.Join(dataDir, "tor", "site", "hostname"), []byte(onion+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	cfg := config.DefaultConfig()
	server := New(nil, cfg, "127.0.0.1", "8080", "test", "", "")
	server.SetDataDir(dataDir)
	request := httptest.NewRequest("GET", "https://internal.example/path", nil)
	request.Host = onion
	request.RemoteAddr = "tor:17"
	request.TLS = &tls.ConnectionState{}
	request = request.WithContext(context.WithValue(request.Context(), trustedProxyContextKey{}, true))
	if got := server.buildURL(request, "/server/help"); got != "http://"+onion+"/server/help" {
		t.Fatalf("Tor URL = %q", got)
	}

	i2pDir := filepath.Join(dataDir, "i2p", "site")
	if err := os.MkdirAll(i2pDir, 0700); err != nil {
		t.Fatal(err)
	}
	destination := make([]byte, 387)
	destination[1] = 251
	private := base64.NewEncoding("ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-~").EncodeToString(destination)
	if err := os.WriteFile(filepath.Join(i2pDir, "site-keys.dat"), []byte(private+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	server.config.Values["server"].(map[string]any)["i2p"].(map[string]any)["enabled"] = true
	i2pAddress := server.localI2PAddress()
	if i2pAddress == "" {
		t.Fatal("I2P address was not derived from persisted key")
	}
	request = httptest.NewRequest("GET", "https://spoofed.example/path", nil)
	request.Host = "alias.i2p"
	request.RemoteAddr = "i2p:global"
	request.Header.Set("X-Forwarded-Host", "clearnet.example")
	request = request.WithContext(context.WithValue(request.Context(), trustedProxyContextKey{}, true))
	if got := server.buildURL(request, "/server/help"); got != "http://"+i2pAddress+"/server/help" {
		t.Fatalf("I2P URL = %q", got)
	}
}

func TestTemplatePathUsesValidatedBaseURL(t *testing.T) {
	for _, test := range []struct {
		base, target, want string
	}{
		{base: "/gateway", target: "/server/help", want: "/gateway/server/help"},
		{base: "/gateway", target: "/server/help?topic=mcp", want: "/gateway/server/help?topic=mcp"},
		{base: "/gateway", target: "https://docs.example/help", want: "https://docs.example/help"},
		{base: "//evil.example", target: "/server/help", want: "/server/help"},
		{base: "/gateway/../admin", target: "/server/help", want: "/server/help"},
	} {
		if got := templatePath(test.base, test.target); got != test.want {
			t.Errorf("templatePath(%q, %q) = %q, want %q", test.base, test.target, got, test.want)
		}
	}
}
