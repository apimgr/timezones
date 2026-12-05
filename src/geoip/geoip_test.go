package geoip

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/apimgr/timezones/src/common/datasource"
)

func TestNewPolicyValidatesAndNormalizesCountryCodes(t *testing.T) {
	policy, err := NewPolicy(true, []string{" cn ", "ru"}, []string{"US"})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(policy.DenyCountries, ",") != "CN,RU" || strings.Join(policy.AllowCountries, ",") != "US" {
		t.Fatalf("normalized policy = %#v", policy)
	}
	for _, codes := range [][]string{{"USA"}, {"1A"}, {"US", "us"}} {
		if _, err := NewPolicy(true, codes, nil); err == nil {
			t.Errorf("NewPolicy(%q) accepted invalid codes", codes)
		}
	}
}

func TestPolicyIsDenyOnlyAndAllowListTakesPrecedence(t *testing.T) {
	location := Location{CountryCode: "CN"}
	policy, err := NewPolicy(true, []string{"CN"}, []string{"US"})
	if err != nil {
		t.Fatal(err)
	}
	if !policy.Blocks(location, true) {
		t.Fatal("allowlist mode did not block a country outside the allow list")
	}
	location.CountryCode = "US"
	if policy.Blocks(location, true) {
		t.Fatal("allowlist mode blocked an allowed country")
	}
	if policy.Blocks(Location{CountryCode: "CN"}, false) {
		t.Fatal("unknown location was blocked")
	}
	policy.Enabled = false
	if policy.Blocks(Location{CountryCode: "CN"}, true) {
		t.Fatal("disabled GeoIP policy blocked a country")
	}
}

func TestMissingAndCorruptDatabasesAreErrors(t *testing.T) {
	db, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for name, status := range db.Health(time.Now()) {
		if status != "error" {
			t.Errorf("Health()[%q] = %q, want error", name, status)
		}
	}

	for _, name := range []string{ASNFile, CountryFile, CityIPv4File, CityIPv6File} {
		if err := os.WriteFile(filepath.Join(db.dir, name), []byte("present"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(db.dir, LastUpdated), []byte(time.Now().Add(-22*24*time.Hour).Format(lastUpdatedFormat)), 0600); err != nil {
		t.Fatal(err)
	}
	for name, status := range db.Health(time.Now()) {
		if status != "error" {
			t.Errorf("corrupt Health()[%q] = %q, want error", name, status)
		}
	}
}

func TestLookupSkipsInternalAddresses(t *testing.T) {
	db, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, address := range []string{"127.0.0.1", "10.1.2.3", "192.168.1.2", "169.254.1.1", "::1", "fc00::1", "fe80::1"} {
		location, found, err := db.Lookup(net.ParseIP(address))
		if err != nil || found || location != (Location{}) {
			t.Errorf("Lookup(%s) = %#v, %t, %v; internal addresses must be skipped", address, location, found, err)
		}
	}
}

func TestEvaluateBypassesAllowlistedAndPrivateAddresses(t *testing.T) {
	db, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	policy, err := NewPolicy(true, []string{"CN"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name        string
		ip          string
		allowlisted bool
	}{
		{name: "allowlisted", ip: "203.0.113.9", allowlisted: true},
		{name: "private", ip: "10.0.0.1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			blocked, _, err := db.Evaluate(net.ParseIP(tc.ip), policy, tc.allowlisted)
			if blocked || err != nil {
				t.Fatalf("Evaluate() = %t, %v", blocked, err)
			}
		})
	}
}

func TestUpdaterRejectsChecksumMismatchBeforeChangingLiveFiles(t *testing.T) {
	payload := []byte("not a valid mmdb, but checksum verification must reject it first")
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, ".sha256") {
			fmt.Fprintln(w, strings.Repeat("0", sha256.Size*2))
			return
		}
		_, _ = w.Write(payload)
	}))
	defer server.Close()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, ASNFile), []byte("previous"), 0600); err != nil {
		t.Fatal(err)
	}
	updater := NewUpdater(server.Client(), server.URL+"/latest", server.URL+"/checksum")
	if err := updater.Update(context.Background(), dir); err == nil || !strings.Contains(err.Error(), "checksum mismatch") {
		t.Fatalf("Update() error = %v, want checksum mismatch", err)
	}
	got, err := os.ReadFile(filepath.Join(dir, ASNFile))
	if err != nil || string(got) != "previous" {
		t.Fatalf("live database after rejected update = %q, %v", got, err)
	}
	if _, err := os.Stat(filepath.Join(dir, LastUpdated)); !os.IsNotExist(err) {
		t.Fatalf("update timestamp exists after rejected update: %v", err)
	}
}

func TestUpdaterUsesCanonicalDatasetsAndChecksumEndpoints(t *testing.T) {
	updater := NewUpdater(nil, "", "")
	want := []dataset{{ASNFile, ASNFile}, {CountryFile, CountryFile}, {CityIPv4File, CityIPv4File}, {CityIPv6File, CityIPv6File}}
	if len(updater.files) != len(want) {
		t.Fatalf("dataset count = %d, want %d", len(updater.files), len(want))
	}
	for index, item := range updater.files {
		if item != want[index] {
			t.Errorf("dataset[%d] = %#v, want %#v", index, item, want[index])
		}
	}
	if updater.latestURL != defaultLatestURL || updater.checksumURL != defaultChecksumURL {
		t.Fatalf("default endpoints = %q and %q", updater.latestURL, updater.checksumURL)
	}
}

func TestGoneGeoIPSourceKeepsLastFileAndWarnsOncePerDay(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "removed", http.StatusGone)
	}))
	defer server.Close()
	dir := t.TempDir()
	previous := []byte("last-known-good file")
	if err := os.WriteFile(filepath.Join(dir, ASNFile), previous, 0600); err != nil {
		t.Fatal(err)
	}
	db, err := New(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.SetUpdater(NewUpdater(server.Client(), server.URL+"/latest", server.URL+"/checksum")); err != nil {
		t.Fatal(err)
	}
	var warnings []string
	db.SetLogger(func(format string, values ...any) {
		message := fmt.Sprintf(format, values...)
		if strings.HasPrefix(message, "Data source ") {
			warnings = append(warnings, message)
		}
	})
	if err := db.Update(context.Background()); err != nil {
		t.Fatalf("Update() returned a permanent source failure: %v", err)
	}
	got, err := os.ReadFile(filepath.Join(dir, ASNFile))
	if err != nil || string(got) != string(previous) {
		t.Fatalf("last-known-good dataset = %q, %v; want %q", got, err, previous)
	}
	if db.Health(time.Now())["geoip_asn"] != "error" {
		t.Fatalf("Health() for removed source = %q, want error", db.Health(time.Now())["geoip_asn"])
	}
	if len(warnings) != 1 || warnings[0] != "Data source geoip_asn is gone: HTTP 410 for "+server.URL+"/latest/"+ASNFile {
		t.Fatalf("gone-source warnings = %#v", warnings)
	}
	state := db.gone["geoip_asn"]
	state.lastWarn = state.lastWarn.Add(-24 * time.Hour)
	db.gone["geoip_asn"] = state
	db.WarnGoneSources(time.Now())
	if len(warnings) != 2 {
		t.Fatalf("daily warning count = %d, want 2 after one day", len(warnings))
	}
}

func TestRemoteSourcesIncludesDatasetAndChecksumURLs(t *testing.T) {
	sources := RemoteSources()
	if len(sources) != 8 {
		t.Fatalf("remote source URL count = %d, want 8", len(sources))
	}
	for index := 0; index < len(sources); index += 2 {
		if sources[index].ID != sources[index+1].ID || !strings.HasSuffix(sources[index+1].URL, ".sha256") {
			t.Errorf("dataset/checksum sources at %d are inconsistent: %#v %#v", index, sources[index], sources[index+1])
		}
	}
}

func TestUpdaterIdentifiesGoneDatasetURL(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	}))
	defer server.Close()
	err := NewUpdater(server.Client(), server.URL+"/latest", server.URL+"/checksum").Update(context.Background(), t.TempDir())
	var gone *datasource.GoneError
	if !errors.As(err, &gone) || gone.SourceID != "geoip_asn" || gone.URL != server.URL+"/latest/"+ASNFile || gone.StatusCode != http.StatusNotFound {
		t.Fatalf("Update() error = %#v, want typed 404 for geoip_asn", err)
	}
}
