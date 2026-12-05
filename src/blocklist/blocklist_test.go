package blocklist

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestParseIPCommentsInvalidLinesAndProtectedRanges(t *testing.T) {
	input := "# comment\n; comment\n203.0.113.7 note\n198.51.100.0/24; source\n10.1.0.0/16\n100.64.10.0/24\nnot-an-ip\n"
	trusted := []netip.Prefix{netip.MustParsePrefix("198.51.100.0/24")}
	parsed, err := Parse(TypeIP, strings.NewReader(input), trusted)
	if err != nil {
		t.Fatal(err)
	}
	if parsed.ValidCount != 1 || parsed.SkippedCount != 4 {
		t.Fatalf("Parse() counts = valid %d skipped %d", parsed.ValidCount, parsed.SkippedCount)
	}
	if got := parsed.IPPrefixes[0].String(); got != "203.0.113.7/32" {
		t.Fatalf("prefix = %q", got)
	}
}

func TestParseRejectsEmptyAndWhollyInvalidLists(t *testing.T) {
	for _, input := range []string{"", "# only comments\n; more comments\n", "garbage\nnot-a-domain\n"} {
		if _, err := Parse(TypeIP, strings.NewReader(input), nil); err == nil {
			t.Errorf("Parse(IP, %q) succeeded", input)
		}
	}
}

func TestParseDomainIDNAWildcardAndPublicSuffix(t *testing.T) {
	input := "# domains\nExample.COM. note\n*.bücher.example; wildcard\n*.com\n*.co.uk\ninvalid_domain.example\n"
	parsed, err := Parse(TypeDomain, strings.NewReader(input), nil)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"example.com", "*.xn--bcher-kva.example"}
	if strings.Join(parsed.Domains, ",") != strings.Join(want, ",") {
		t.Fatalf("domains = %#v, want %#v", parsed.Domains, want)
	}
	if parsed.SkippedCount != 3 {
		t.Fatalf("SkippedCount = %d, want 3", parsed.SkippedCount)
	}
}

func TestNormalizeDomainRemovesUserInfoPortAndPath(t *testing.T) {
	for input, want := range map[string]string{
		" HTTPS://user:secret@Example.COM.:8443/path ": "example.com",
		"example.com:443":                    "example.com",
		"https://xn--bcher-kva.example/path": "xn--bcher-kva.example",
	} {
		got, ok := NormalizeDomain(input)
		if !ok || got != want {
			t.Errorf("NormalizeDomain(%q) = %q, %t; want %q", input, got, ok, want)
		}
	}
	for _, input := range []string{"", "null", "192.0.2.1", "[2001:db8::1]:443", "-bad.example"} {
		if _, ok := NormalizeDomain(input); ok {
			t.Errorf("NormalizeDomain(%q) unexpectedly accepted value", input)
		}
	}
}

func TestValidateConfigEnforcesSourceSchema(t *testing.T) {
	valid := Config{Enabled: true, ExtraSources: []Source{{ID: "my_list_1", Type: TypeDomain, URL: "https://lists.example/list", Enabled: true}}}
	if err := ValidateConfig(valid); err != nil {
		t.Fatal(err)
	}
	invalid := []Config{
		{ExtraSources: []Source{{ID: BuiltinID, Type: TypeIP, URL: "https://example.com", Enabled: true}}},
		{ExtraSources: []Source{{ID: "UpperCase", Type: TypeIP, URL: "https://example.com", Enabled: true}}},
		{ExtraSources: []Source{{ID: "list", Type: TypeIP, URL: "http://example.com", Enabled: true}}},
		{ExtraSources: []Source{{ID: "list", Type: "user_agent", URL: "https://example.com", Enabled: true}}},
		{ExtraSources: []Source{{ID: "same", Type: TypeIP, URL: "https://one.example", Enabled: true}, {ID: "same", Type: TypeIP, URL: "https://two.example", Enabled: true}}},
	}
	for _, config := range invalid {
		if err := ValidateConfig(config); err == nil {
			t.Errorf("ValidateConfig(%#v) succeeded", config)
		}
	}
}

func TestManagerMatchesIPAndDomainAndHotReloadsConfig(t *testing.T) {
	dir := t.TempDir()
	writeList(t, dir, "firehol_level1", "203.0.113.8\n")
	writeList(t, dir, "domains", "example.com\n*.bad.example\n")
	writeUpdated(t, dir, "firehol_level1", time.Now())
	writeUpdated(t, dir, "domains", time.Now())
	manager, err := New(dir, Config{Enabled: true, ExtraSources: []Source{{ID: "domains", Type: TypeDomain, URL: "https://lists.example/domains", Enabled: true}}})
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	if id, blocked := manager.CheckIP(net.ParseIP("203.0.113.8")); !blocked || id != BuiltinID {
		t.Fatalf("CheckIP() = %q, %t", id, blocked)
	}
	if id, blocked := manager.CheckDomains([]string{"https://sub.bad.example:8443/path"}); !blocked || id != "domains" {
		t.Fatalf("CheckDomains(wildcard) = %q, %t", id, blocked)
	}
	if _, blocked := manager.CheckDomains([]string{"bad.example"}); blocked {
		t.Fatal("wildcard matched its base domain")
	}
	if _, blocked := manager.CheckRequestDomains("https://safe.example", "https://sub.bad.example", "user@neutral.example.net", []string{"https://safe.example/resource"}); blocked {
		t.Fatal("Referer was considered despite a non-empty Origin")
	}
	if id, blocked := manager.CheckRequestDomains("", "https://sub.bad.example", "user@neutral.example.net", nil); !blocked || id != "domains" {
		t.Fatalf("CheckRequestDomains() = %q, %t", id, blocked)
	}
	if err := manager.Reload(Config{Enabled: true}); err != nil {
		t.Fatal(err)
	}
	if _, blocked := manager.CheckDomains([]string{"example.com"}); blocked {
		t.Fatal("removed source remained active after hot reload")
	}
}

func TestUpdateInstallsSourcesIndependentlyAndKeepsLastGoodOnFailure(t *testing.T) {
	var mu sync.RWMutex
	contents := map[string]string{
		"/firehol": "203.0.113.9\n",
		"/ip":      "198.51.100.20\n",
		"/domain":  "blocked.example\n",
	}
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.RLock()
		body, exists := contents[r.URL.Path]
		mu.RUnlock()
		if !exists {
			http.NotFound(w, r)
			return
		}
		_, _ = fmt.Fprint(w, body)
	}))
	defer server.Close()
	config := Config{Enabled: true, ExtraSources: []Source{
		{ID: "bad_hosts", Type: TypeDomain, URL: server.URL + "/domain", Enabled: true},
		{ID: "bad_ips", Type: TypeIP, URL: server.URL + "/ip", Enabled: true},
	}}
	manager, err := New(t.TempDir(), config,
		WithHTTPClient(server.Client()), WithBuiltinURL(server.URL+"/firehol"))
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	if err := manager.Update(context.Background()); err != nil {
		t.Fatal(err)
	}
	if id, blocked := manager.CheckIP(net.ParseIP("198.51.100.20")); !blocked || id != "bad_ips" {
		t.Fatalf("CheckIP(updated) = %q, %t", id, blocked)
	}
	if id, blocked := manager.CheckDomains([]string{"blocked.example"}); !blocked || id != "bad_hosts" {
		t.Fatalf("CheckDomains(updated) = %q, %t", id, blocked)
	}
	old, err := os.ReadFile(filepath.Join(manager.dir, "bad_ips.txt"))
	if err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	contents["/ip"] = "invalid\n"
	mu.Unlock()
	if err := manager.Update(context.Background()); err == nil {
		t.Fatal("Update() succeeded with an invalid replacement source")
	}
	got, err := os.ReadFile(filepath.Join(manager.dir, "bad_ips.txt"))
	if err != nil || string(got) != string(old) {
		t.Fatalf("last good list = %q, %v; want %q", got, err, old)
	}
	if id, blocked := manager.CheckIP(net.ParseIP("198.51.100.20")); !blocked || id != "bad_ips" {
		t.Fatalf("CheckIP(last good) = %q, %t", id, blocked)
	}
	if _, err := os.Stat(filepath.Join(manager.dir, "bad_ips.last_updated")); err != nil {
		t.Fatalf("last good timestamp missing: %v", err)
	}
}

func TestHealthReportsNeverLoadedAndStaleSources(t *testing.T) {
	dir := t.TempDir()
	writeList(t, dir, "stale", "blocked.example\n")
	writeUpdated(t, dir, "stale", time.Now().Add(-73*time.Hour))
	writeList(t, dir, "empty", "# no usable entries\n")
	writeUpdated(t, dir, "empty", time.Now())
	manager, err := New(dir, Config{Enabled: true, ExtraSources: []Source{{ID: "stale", Type: TypeDomain, URL: "https://lists.example/stale", Enabled: true}, {ID: "new", Type: TypeIP, URL: "https://lists.example/new", Enabled: true}, {ID: "empty", Type: TypeDomain, URL: "https://lists.example/empty", Enabled: true}}})
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	health := manager.Health(time.Now())
	if health["blocklist_stale"].Status != "degraded" || health["blocklist_new"].Status != "error" || health["blocklist_empty"].Status != "error" || health["blocklist_"+BuiltinID].Status != "error" {
		t.Fatalf("Health() = %#v", health)
	}
}

func TestGoneBlocklistSourceRetainsLastGoodDataAndDegradesHealth(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/builtin" {
			_, _ = fmt.Fprintln(w, "203.0.113.9")
			return
		}
		http.Error(w, "removed", http.StatusGone)
	}))
	defer server.Close()
	dir := t.TempDir()
	writeList(t, dir, "removed", "blocked.example\n")
	writeUpdated(t, dir, "removed", time.Now())
	var warnings []string
	manager, err := New(dir, Config{Enabled: true, ExtraSources: []Source{{ID: "removed", Type: TypeDomain, URL: server.URL, Enabled: true}}},
		WithHTTPClient(server.Client()), WithBuiltinURL(server.URL+"/builtin"), WithLogger(func(format string, values ...any) { warnings = append(warnings, fmt.Sprintf(format, values...)) }))
	if err != nil {
		t.Fatal(err)
	}
	defer manager.Close()
	for range 2 {
		if err := manager.Update(context.Background()); err != nil {
			t.Fatalf("Update() returned a permanent source failure: %v", err)
		}
	}
	if id, blocked := manager.CheckDomains([]string{"blocked.example"}); !blocked || id != "removed" {
		t.Fatalf("last-known-good source result = %q, %t", id, blocked)
	}
	if health := manager.Health(time.Now())["blocklist_removed"].Status; health != "degraded" {
		t.Fatalf("gone blocklist health = %q, want degraded", health)
	}
	if len(warnings) != 1 || warnings[0] != "Data source removed is gone: HTTP 410 for "+server.URL {
		t.Fatalf("gone-source warnings = %#v", warnings)
	}
}

func writeList(t *testing.T, dir, id, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, id+".txt"), []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
}

func writeUpdated(t *testing.T, dir, id string, when time.Time) {
	t.Helper()
	content := when.UTC().Format(time.RFC3339) + "\n"
	if err := os.WriteFile(filepath.Join(dir, id+".last_updated"), []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
}
