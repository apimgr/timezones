package server

import (
	"context"
	"encoding/xml"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/apimgr/timezones/src/database"
	"golang.org/x/net/html"
)

func TestPublicFeedsAreValidRequestAwareXML(t *testing.T) {
	t.Setenv("DOMAIN", "timezones.example.test")
	s := newTestServer(t)
	s.port = "443"
	for _, test := range []struct {
		path, contentType, root string
	}{
		{"/feed.xml", "application/atom+xml; charset=utf-8", "feed"},
		{"/rss.xml", "application/rss+xml; charset=utf-8", "rss"},
		{"/sitemap.xml", "application/xml; charset=utf-8", "urlset"},
	} {
		t.Run(test.path, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "https://timezones.example.test"+test.path, nil)
			rec := httptest.NewRecorder()
			serveTestRequest(s, rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, want 200: %s", rec.Code, rec.Body.String())
			}
			if got := rec.Header().Get("Content-Type"); got != test.contentType {
				t.Fatalf("content type = %q, want %q", got, test.contentType)
			}
			var document struct {
				XMLName xml.Name
			}
			if err := xml.Unmarshal(rec.Body.Bytes(), &document); err != nil {
				t.Fatalf("response is not valid XML: %v", err)
			}
			if document.XMLName.Local != test.root {
				t.Fatalf("XML root = %q, want %q", document.XMLName.Local, test.root)
			}
			if test.path == "/sitemap.xml" && !strings.Contains(rec.Body.String(), "https://timezones.example.test/") {
				t.Fatalf("sitemap omitted request origin: %s", rec.Body.String())
			}
		})
	}
}

func TestSecurityPolicyAndThanksAPIMirrorPublicPages(t *testing.T) {
	ctx := context.Background()
	root := clientUpdateTempDir(t)
	store, err := database.Open(ctx, database.Options{Driver: "sqlite", Path: filepath.Join(root, "security-api.db")})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	credit := "Researcher Example"
	if err := store.InsertSecurityReport(ctx, "sec_aaaaaaaaaaaaaaaa", 12, "high", "API", []byte("encrypted"), "aes-256-gcm", nil, "name", &credit, false, "status-hash"); err != nil {
		t.Fatal(err)
	}
	status := "disclosed"
	if _, _, err := store.UpdateSecurityReport(ctx, "sec_aaaaaaaaaaaaaaaa", &status, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	server := newTestServer(t)
	server.SetDatabase(store)
	policyRequest := httptest.NewRequest(http.MethodGet, "/api/v1/server/security/policy", nil)
	policyRequest.Header.Set("Accept", "application/json")
	policyResponse := httptest.NewRecorder()
	server.Router().ServeHTTP(policyResponse, policyRequest)
	if policyResponse.Code != http.StatusOK {
		t.Fatalf("security policy API status = %d: %s", policyResponse.Code, policyResponse.Body)
	}
	policy := decodeAPIResponse(t, policyResponse.Body.Bytes())
	policyData, ok := policy.Data.(map[string]any)
	if !ok || policyData["policy"] == "" {
		t.Fatalf("security policy API data = %#v", policy.Data)
	}

	thanksRequest := httptest.NewRequest(http.MethodGet, "/api/v1/server/security/thanks", nil)
	thanksRequest.Header.Set("Accept", "application/json")
	thanksResponse := httptest.NewRecorder()
	server.Router().ServeHTTP(thanksResponse, thanksRequest)
	if thanksResponse.Code != http.StatusOK {
		t.Fatalf("security thanks API status = %d: %s", thanksResponse.Code, thanksResponse.Body)
	}
	thanks := decodeAPIResponse(t, thanksResponse.Body.Bytes())
	thanksData, ok := thanks.Data.(map[string]any)
	if !ok {
		t.Fatalf("security thanks API data = %#v", thanks.Data)
	}
	entries, ok := thanksData["entries"].([]any)
	if !ok || len(entries) != 1 {
		t.Fatalf("security thanks entries = %#v", thanksData["entries"])
	}
	entry, ok := entries[0].(map[string]any)
	if !ok || entry["credit"] != credit || entry["severity"] != "high" {
		t.Fatalf("security thanks entry = %#v", entries[0])
	}
	if _, err := time.Parse("2006-01-02", entry["date"].(string)); err != nil {
		t.Fatalf("security thanks date is not ISO 8601: %v", err)
	}

	pageServer := newTestServer(t)
	pageServer.SetDatabase(store)
	pageRequest := httptest.NewRequest(http.MethodGet, "/server/security/thanks", nil)
	pageRequest.Header.Set("Accept", "text/html")
	pageResponse := httptest.NewRecorder()
	serveTestRequest(pageServer, pageResponse, pageRequest)
	if pageResponse.Code != http.StatusOK {
		t.Fatalf("populated security thanks page status = %d: %s", pageResponse.Code, pageResponse.Body)
	}
	htmlRoot, err := html.Parse(strings.NewReader(pageResponse.Body.String()))
	if err != nil {
		t.Fatalf("parse populated security thanks page: %v", err)
	}
	assertPageConformance(t, htmlRoot)
	if !strings.Contains(pageResponse.Body.String(), "table-wrapper") || !strings.Contains(pageResponse.Body.String(), "data-table") {
		t.Fatal("populated security thanks page is missing the required table components")
	}
}

func TestSitemapHonorsConfiguredRobotsPolicy(t *testing.T) {
	t.Setenv("DOMAIN", "timezones.example.test")
	s := newTestServer(t)
	s.port = "80"
	s.config.WebRobots.Allow = []string{"/server", "/timezones"}
	s.config.WebRobots.Deny = []string{"/server/security", "/timezones/utc/America/Detroit"}
	req := httptest.NewRequest(http.MethodGet, "http://timezones.example.test/sitemap.xml", nil)
	rec := httptest.NewRecorder()
	serveTestRequest(s, rec, req)
	body := rec.Body.String()
	for _, excluded := range []string{"/", "/server/security", "/server/contact", "/timezones/utc/America/Detroit"} {
		if strings.Contains(body, "http://timezones.example.test"+excluded+"<") || strings.Contains(body, "http://timezones.example.test"+excluded+"</loc>") {
			t.Errorf("sitemap included denied or unallowed URL %q", excluded)
		}
	}
	if !strings.Contains(body, "http://timezones.example.test/server/about") || !strings.Contains(body, "http://timezones.example.test/timezones/utc/America/New_York") {
		t.Fatal("sitemap omitted allowed server or timezone URLs")
	}
}

func TestSecurityAPIWithoutDatabaseReturnsSafeUnavailableResponse(t *testing.T) {
	s := newTestServer(t)
	s.SetDatabase(nil)
	s.port = "443"
	req := httptest.NewRequest(http.MethodGet, "/api/v1/server/security", nil)
	rec := httptest.NewRecorder()
	serveTestRequest(s, rec, req)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503: %s", rec.Code, rec.Body.String())
	}
	response := decodeAPIResponse(t, rec.Body.Bytes())
	if response.OK {
		t.Fatal("security response reported success without report storage")
	}
	if strings.Contains(strings.ToLower(rec.Body.String()), "database") || strings.Contains(strings.ToLower(rec.Body.String()), "installation_secret") {
		t.Fatalf("response exposed an internal storage detail: %s", rec.Body.String())
	}
}

func TestSecurityTxtOmitsUnverifiableReportLink(t *testing.T) {
	t.Setenv("DOMAIN", "timezones.example.test")
	s := newTestServer(t)
	s.SetDatabase(nil)
	s.port = "443"
	req := httptest.NewRequest(http.MethodGet, "https://timezones.example.test/.well-known/security.txt", nil)
	rec := httptest.NewRecorder()
	serveTestRequest(s, rec, req)
	body := rec.Body.String()
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "text/plain; charset=utf-8" {
		t.Fatalf("security.txt response = %d, %q", rec.Code, rec.Header().Get("Content-Type"))
	}
	if !strings.Contains(body, "Policy: https://timezones.example.test/server/security/policy") {
		t.Fatalf("security.txt omitted policy URL: %s", body)
	}
	if strings.Contains(body, "security_id=") {
		t.Fatalf("security.txt exposed a report link without a signing key: %s", body)
	}
}

func TestPreferencesCSRFFailureUsesTheServerRenderedErrorPage(t *testing.T) {
	s := newTestServer(t)
	req := httptest.NewRequest(http.MethodPost, "/server/preferences", strings.NewReader("theme=dark"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec := httptest.NewRecorder()
	s.handlePreferencesSave(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusForbidden)
	}
	if !strings.Contains(rec.Header().Get("Content-Type"), "text/html") {
		t.Fatalf("content type = %q, want HTML", rec.Header().Get("Content-Type"))
	}
	if !strings.Contains(rec.Body.String(), "Request rejected") || !strings.Contains(rec.Body.String(), "form expired") {
		t.Fatalf("response did not render the themed error page: %s", rec.Body.String())
	}
}
