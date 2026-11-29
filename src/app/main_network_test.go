package app

import (
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
)

func TestParseListenerPorts(t *testing.T) {
	tests := []struct {
		name    string
		value   string
		want    []string
		wantErr bool
	}{
		{name: "single port", value: "8080", want: []string{"8080"}},
		{name: "trimmed dual ports", value: " 80, 443 ", want: []string{"80", "443"}},
		{name: "canonicalizes leading zeros", value: "00080,00443", want: []string{"80", "443"}},
		{name: "empty", value: "", wantErr: true},
		{name: "too many ports", value: "80,443,8080", wantErr: true},
		{name: "zero", value: "0", wantErr: true},
		{name: "above maximum", value: "65536", wantErr: true},
		{name: "non numeric", value: "https", wantErr: true},
		{name: "duplicate after normalization", value: "080,80", wantErr: true},
		{name: "empty second port", value: "80,", wantErr: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			got, err := parseListenerPorts(test.value)
			if (err != nil) != test.wantErr {
				t.Fatalf("parseListenerPorts(%q) error = %v, wantErr %t", test.value, err, test.wantErr)
			}
			if err == nil && !reflect.DeepEqual(got, test.want) {
				t.Fatalf("parseListenerPorts(%q) = %#v, want %#v", test.value, got, test.want)
			}
		})
	}
}

func TestNormalizeListenAddress(t *testing.T) {
	for _, test := range []struct{ input, want string }{
		{input: " 127.0.0.1 ", want: "127.0.0.1"},
		{input: "[::1]", want: "::1"},
		{input: "::", want: "::"},
	} {
		if got := normalizeListenAddress(test.input); got != test.want {
			t.Errorf("normalizeListenAddress(%q) = %q, want %q", test.input, got, test.want)
		}
	}
}

func TestSSLConfigFromValues(t *testing.T) {
	t.Setenv("DOMAIN", "env.example.invalid,alias.example.invalid")
	configDir := filepath.Join(t.TempDir(), "config")
	values := map[string]any{
		"server": map[string]any{
			"fqdn": " primary.example.invalid,secondary.example.invalid ",
			"ssl": map[string]any{
				"enabled":     true,
				"cert":        "certs/site.pem",
				"key":         "/etc/timezones/site.key",
				"min_version": "TLS1.3",
				"letsencrypt": map[string]any{
					"enabled":      true,
					"email":        "admin@example.invalid",
					"challenge":    "dns-01",
					"dns_provider": "test-provider",
				},
			},
		},
		"unrelated": "ignored",
	}

	got := sslConfigFromValues(values, configDir)
	if !got.Enabled || got.CertFile != filepath.Join(configDir, "certs/site.pem") || got.KeyFile != "/etc/timezones/site.key" {
		t.Fatalf("SSL paths/settings = %+v", got)
	}
	if got.FQDN != "primary.example.invalid" || got.MinVersion != "TLS1.3" || got.ConfigDir != configDir || got.CertPath != filepath.Join(configDir, "ssl") {
		t.Fatalf("SSL metadata = %+v", got)
	}
	if !got.LetsEncrypt.Enabled || got.LetsEncrypt.Email != "admin@example.invalid" || got.LetsEncrypt.Challenge != "dns-01" || got.LetsEncrypt.DNSProviderType != "test-provider" {
		t.Fatalf("Let's Encrypt settings = %+v", got.LetsEncrypt)
	}

	got = sslConfigFromValues(map[string]any{}, configDir)
	if got.FQDN != "env.example.invalid" || got.Enabled || got.LetsEncrypt.Enabled {
		t.Fatalf("empty SSL configuration should use the first DOMAIN value: %+v", got)
	}
}

func TestConfiguredDomains(t *testing.T) {
	t.Setenv("DOMAIN", "one.example.invalid, two.example.invalid,one.example.invalid,,")
	want := []string{"primary.example.invalid", "one.example.invalid", "two.example.invalid"}
	if got := configuredDomains(" primary.example.invalid "); !reflect.DeepEqual(got, want) {
		t.Fatalf("configuredDomains() = %#v, want %#v", got, want)
	}
}

func TestCheckStatusReportsOverlayHealth(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/server/healthz" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"data":{"features":{"tor":{"state":"running","status":"healthy","hostname":"hidden.onion"},"i2p":{"state":"running","status":"healthy","hostname":"site.b32.i2p","provider":"sam"}}}}`)
	}))
	defer server.Close()
	_, port, err := strings.Cut(strings.TrimPrefix(server.URL, "http://"), ":")
	if !err {
		t.Fatalf("test server URL has no port: %q", server.URL)
	}
	port = strings.TrimSuffix(port, "/")

	originalStdout := os.Stdout
	reader, writer, pipeErr := os.Pipe()
	if pipeErr != nil {
		t.Fatalf("create stdout pipe: %v", pipeErr)
	}
	os.Stdout = writer
	status := checkStatus("127.0.0.1", port)
	_ = writer.Close()
	os.Stdout = originalStdout
	output, readErr := io.ReadAll(reader)
	_ = reader.Close()
	if readErr != nil {
		t.Fatalf("read status output: %v", readErr)
	}
	if status != 0 {
		t.Fatalf("checkStatus() = %d, want healthy status 0", status)
	}
	for _, expected := range []string{"tor: state=running status=healthy hostname=hidden.onion", "i2p: state=running status=healthy hostname=site.b32.i2p provider=sam"} {
		if !strings.Contains(string(output), expected) {
			t.Errorf("status output %q does not contain %q", output, expected)
		}
	}
	if _, err := strconv.Atoi(port); err != nil {
		t.Fatalf("test server port %q is not numeric: %v", port, err)
	}
}

func TestCheckStatusRejectsInvalidOrUnhealthyEndpoints(t *testing.T) {
	if got := checkStatus("127.0.0.1", "not-a-port"); got != 1 {
		t.Fatalf("checkStatus with invalid port = %d, want 1", got)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer server.Close()
	_, port, err := strings.Cut(strings.TrimPrefix(server.URL, "http://"), ":")
	if !err {
		t.Fatalf("test server URL has no port: %q", server.URL)
	}
	if got := checkStatus("127.0.0.1", port); got != 1 {
		t.Fatalf("checkStatus with unhealthy endpoint = %d, want 1", got)
	}
}
