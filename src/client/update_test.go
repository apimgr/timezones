package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/spf13/viper"
)

func TestCompareCLIVersions(t *testing.T) {
	tests := []struct {
		current string
		target  string
		want    int
		valid   bool
	}{
		{current: "1.2.3", target: "1.2.4", want: -1, valid: true},
		{current: "v2.0.0", target: "1.99.99", want: 1, valid: true},
		{current: "1.2.3-rc.2", target: "1.2.3-rc.10", want: -1, valid: true},
		{current: "1.2.3-rc.1", target: "1.2.3", want: -1, valid: true},
		{current: "1.2.3", target: "1.2.3+build.2", want: 0, valid: true},
		{current: "devel", target: "1.2.3", valid: false},
	}
	for _, test := range tests {
		got, valid := compareCLIVersions(test.current, test.target)
		if got != test.want || valid != test.valid {
			t.Errorf("compareCLIVersions(%q, %q) = (%d, %t), want (%d, %t)", test.current, test.target, got, valid, test.want, test.valid)
		}
	}
}

func TestShouldInstallCLIUpdate(t *testing.T) {
	tests := []struct {
		name        string
		mode        string
		automatic   bool
		interactive bool
		want        bool
	}{
		{name: "explicit update installs without prompting", mode: "yes", interactive: true, want: true},
		{name: "automatic noninteractive update", automatic: true, want: true},
		{name: "automatic interactive update prompts", automatic: true, interactive: true},
		{name: "check never installs", mode: "check", automatic: true, want: false},
		{name: "disabled automatic update", want: false},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := shouldInstallCLIUpdate(test.mode, test.automatic, test.interactive); got != test.want {
				t.Errorf("shouldInstallCLIUpdate() = %t, want %t", got, test.want)
			}
		})
	}
}

func TestDiscoverCLIUpdateUsesAutodiscoverEnvelope(t *testing.T) {
	var gotPath, gotAgent, gotAuthorization string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotAgent = r.Header.Get("User-Agent")
		gotAuthorization = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"data":{"cli_versions":{"linux-amd64":{"version":"1.2.3","sha256":"` + strings.Repeat("a", 64) + `"}},"cli_min_version":"1.1.0"}}`))
	}))
	defer server.Close()

	client := newAPIClient(server.URL+"/prefix/", "v1", "owner-token", time.Second, 0, 0)
	releases, minimum, err := discoverCLIUpdate(context.Background(), client)
	if err != nil {
		t.Fatalf("discoverCLIUpdate() error = %v", err)
	}
	if gotPath != "/prefix/api/autodiscover" {
		t.Errorf("request path = %q", gotPath)
	}
	if gotAgent != "timezones-cli/"+Version {
		t.Errorf("User-Agent = %q", gotAgent)
	}
	if gotAuthorization != "Bearer owner-token" {
		t.Errorf("Authorization = %q", gotAuthorization)
	}
	if minimum != "1.1.0" || releases.CLIVersions["linux-amd64"].Version != "1.2.3" {
		t.Errorf("discoverCLIUpdate() = (%+v, %q), want release 1.2.3 and minimum 1.1.0", releases, minimum)
	}
}

func TestDiscoverCLIUpdateRejectsUnusableResponses(t *testing.T) {
	tests := []struct {
		name       string
		statusCode int
		body       string
	}{
		{name: "http error", statusCode: http.StatusServiceUnavailable, body: `{"ok":false}`},
		{name: "malformed JSON", statusCode: http.StatusOK, body: `{`},
		{name: "negative envelope", statusCode: http.StatusOK, body: `{"ok":false,"data":{}}`},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(test.statusCode)
				_, _ = w.Write([]byte(test.body))
			}))
			defer server.Close()
			client := newAPIClient(server.URL, "v1", "", time.Second, 0, 0)
			if _, _, err := discoverCLIUpdate(context.Background(), client); err == nil {
				t.Fatal("discoverCLIUpdate() returned no error for an unusable response")
			}
		})
	}
}

func TestCheckCLIUpdateSkipsDevelAndReportsForcedMinimum(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	previousVersion := Version
	Version = "devel"
	t.Cleanup(func() { Version = previousVersion })
	client := newAPIClient("http://127.0.0.1:1", "v1", "", time.Second, 0, 0)
	if err := checkCLIUpdate(context.Background(), client, viper.New(), "", nil); err != nil {
		t.Fatalf("devel CLI check unexpectedly returned an error: %v", err)
	}

	Version = "1.0.0"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"data":{"cli_versions":{},"cli_min_version":"2.0.0"}}`))
	}))
	defer server.Close()
	client = newAPIClient(server.URL, "v1", "", time.Second, 0, 0)
	cfg := viper.New()
	setCLIDefaults(cfg)
	cfg.Set("logging.file", filepath.Join(t.TempDir(), "cli.log"))
	err := checkCLIUpdate(context.Background(), client, cfg, "", nil)
	if err == nil {
		t.Fatal("outdated CLI was allowed to continue")
	}
	if !strings.Contains(err.Error(), "requires 2.0.0") {
		t.Errorf("forced update error = %q", err)
	}
}

func TestInstallCLIUpdateRejectsInvalidChecksumAndInsecureURL(t *testing.T) {
	cfg := viper.New()
	setCLIDefaults(cfg)
	cfg.Set("logging.file", filepath.Join(t.TempDir(), "cli.log"))
	client := newAPIClient("https://updates.example.test", "v1", "", time.Second, 0, 0)
	if err := installCLIUpdate(context.Background(), client, cliUpdateRelease{Version: "2.0.0", SHA256: "invalid"}, cfg); err == nil {
		t.Fatal("invalid published checksum was accepted")
	}
	if err := installCLIUpdate(context.Background(), newAPIClient("http://updates.example.test", "v1", "", time.Second, 0, 0), cliUpdateRelease{Version: "2.0.0", SHA256: strings.Repeat("a", 64)}, cfg); err == nil || !strings.Contains(err.Error(), "HTTPS") {
		t.Fatalf("insecure update URL error = %v, want HTTPS requirement", err)
	}
}
