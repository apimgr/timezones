package server

import (
	"context"
	"encoding/json"
	"encoding/xml"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/apimgr/timezones/src/cache"
	"github.com/apimgr/timezones/src/config"
	serverdb "github.com/apimgr/timezones/src/database"
	"github.com/apimgr/timezones/src/timezones"
)

const fixtureJSON = `[
	{
		"value": "Eastern Standard Time",
		"abbr": "EST",
		"offset": -5,
		"isdst": false,
		"text": "(UTC-05:00) Eastern Time (US & Canada)",
		"utc": ["America/New_York", "America/Detroit"]
	},
	{
		"value": "Pacific Standard Time",
		"abbr": "PST",
		"offset": -8,
		"isdst": true,
		"text": "(UTC-08:00) Pacific Time (US & Canada)",
		"utc": ["America/Los_Angeles"]
	}
]`

func TestHealthFrontendFormatting(t *testing.T) {
	now := time.Date(2026, time.January, 2, 12, 0, 0, 0, time.UTC)
	if got := formatHealthFrontendUptime(now.Add(-2*24*time.Hour-5*time.Hour-30*time.Minute), now, "en"); got != "2 days 5 hours" {
		t.Fatalf("formatted uptime = %q", got)
	}
	if got := formatHealthFrontendUptime(now.Add(-45*time.Second), now, "en"); got != "45 seconds" {
		t.Fatalf("short uptime = %q", got)
	}
	if got := formatHealthCount(1234567); got != "1,234,567" {
		t.Fatalf("formatted count = %q", got)
	}
}

func newTestServer(t *testing.T) *Server {
	t.Helper()
	svc, err := timezones.NewService([]byte(fixtureJSON))
	if err != nil {
		t.Fatalf("NewService() unexpected error: %v", err)
	}
	cfg := config.DefaultConfig()
	server := New(svc, cfg, "127.0.0.1", "8080", "1.0.0-test", "2024-01-01T00:00:00Z", "abcdef")
	server.SetDataDir(t.TempDir())
	store, err := serverdb.Open(context.Background(), serverdb.Options{Driver: "sqlite", Path: filepath.Join(t.TempDir(), "server.db")})
	if err != nil {
		t.Fatalf("open server database: %v", err)
	}
	server.SetDatabase(store)
	t.Cleanup(func() { _ = store.Close() })
	return server
}

func newHealthyTestServer(t *testing.T) *Server {
	t.Helper()
	server := newTestServer(t)
	store, err := serverdb.Open(context.Background(), serverdb.Options{Driver: "sqlite", Path: filepath.Join(t.TempDir(), "health.db")})
	if err != nil {
		t.Fatalf("open health test database: %v", err)
	}
	server.SetDatabase(store)
	server.SetSchedulerStatus(func() bool { return true })
	t.Cleanup(func() { _ = store.Close() })
	return server
}

func TestRateLimitFallsBackToPersistentDatabaseAndMarksCacheDegraded(t *testing.T) {
	server := newHealthyTestServer(t)
	server.SetCacheProbe(&cache.Redis{})
	for index := 0; index < 2; index++ {
		allowed, _ := server.consumeRateLimit("ip:192.0.2.9:read", 2, time.Minute)
		if !allowed {
			t.Fatalf("request %d was unexpectedly denied", index+1)
		}
	}
	if allowed, retry := server.consumeRateLimit("ip:192.0.2.9:read", 2, time.Minute); allowed || retry < 1 {
		t.Fatalf("over-limit request allowed=%t retry=%d", allowed, retry)
	}
	count, _, err := server.db.RateLimitCount(context.Background(), rateLimitMirrorKey("ip:192.0.2.9:read"), time.Minute, time.Now())
	if err != nil || count < 2 {
		t.Fatalf("persisted fallback count=%v err=%v", count, err)
	}
	if got := server.cacheStatus(); got != "degraded" {
		t.Fatalf("cache status = %q, want degraded", got)
	}
}

func serveTestRequest(s *Server, w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("User-Agent") == "" {
		r.Header.Set("User-Agent", "Mozilla/5.0 test")
	}
	s.Router().ServeHTTP(w, r)
}

func decodeAPIResponse(t *testing.T, body []byte) APIResponse {
	t.Helper()
	var resp APIResponse
	if err := json.Unmarshal(body, &resp); err != nil {
		t.Fatalf("failed to decode APIResponse: %v (body: %s)", err, body)
	}
	return resp
}

// TestTokenViewCookieUsesConfiguredBasePath verifies token reveal cookies remain scoped under a configured path prefix.
func TestTokenViewCookieUsesConfiguredBasePath(t *testing.T) {
	s := newTestServer(t)
	s.config.Server.BaseURL = "/gateway"
	request := httptest.NewRequest(http.MethodGet, "http://example.test/gateway/server/preferences/tokens", nil)
	recorder := httptest.NewRecorder()
	s.setTokenViewCookie(recorder, request, "primary", 60)
	cookies := recorder.Result().Cookies()
	if len(cookies) != 1 || cookies[0].Path != "/gateway/server/preferences/tokens" {
		t.Fatalf("token view cookie path = %v, want /gateway/server/preferences/tokens", cookies)
	}
}

// TestNewServerAndRouter verifies New() wires up a usable router.
func TestNewServerAndRouter(t *testing.T) {
	s := newTestServer(t)
	if s.Router() == nil {
		t.Fatal("Router() returned nil")
	}
}

// TestHandleHome covers the homepage renders successfully.
func TestHandleHome(t *testing.T) {
	s := newTestServer(t)
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	rec := httptest.NewRecorder()
	serveTestRequest(s, rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d, body=%s", rec.Code, http.StatusOK, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "<h1 class=\"page-title\">Find a timezone</h1>") || !strings.Contains(rec.Body.String(), `class="page-header page-header--hero text-center stack"`) || !strings.Contains(rec.Body.String(), `name="q"`) || !strings.Contains(rec.Body.String(), `action="/timezones/search"`) {
		t.Error("home page missing expected title")
	}
}

func TestHomepageAPIUsesLocalizedDataContract(t *testing.T) {
	s := newTestServer(t)
	req := httptest.NewRequest(http.MethodGet, "/api/v1/homepage", nil)
	recorder := httptest.NewRecorder()
	serveTestRequest(s, recorder, req)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", recorder.Code, http.StatusOK)
	}
	var response struct {
		OK   bool `json:"ok"`
		Data struct {
			Title         string          `json:"title"`
			Description   string          `json:"description"`
			Badge         json.RawMessage `json:"badge"`
			LeadComponent string          `json:"lead_component"`
			Actions       []any           `json:"actions"`
			Stats         []any           `json:"stats"`
			Sections      []any           `json:"sections"`
		} `json:"data"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if !response.OK || response.Data.Title != "Find a timezone" || response.Data.Description == "" || string(response.Data.Badge) != "null" || response.Data.LeadComponent != "timezone-search" || len(response.Data.Actions) != 1 || response.Data.Stats == nil || response.Data.Sections == nil {
		t.Fatalf("homepage contract = %+v", response)
	}
	var envelope map[string]json.RawMessage
	if err := json.Unmarshal(recorder.Body.Bytes(), &envelope); err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(envelope["data"], &fields); err != nil {
		t.Fatal(err)
	}
	if len(fields) != 7 {
		t.Fatalf("homepage fields = %v, want exactly seven fields", fields)
	}
	spanishRequest := httptest.NewRequest(http.MethodGet, "/api/v1/homepage?lang=es", nil)
	spanishResponse := httptest.NewRecorder()
	serveTestRequest(s, spanishResponse, spanishRequest)
	var localized struct {
		Data struct {
			Title   string `json:"title"`
			Actions []struct {
				Label string `json:"label"`
			} `json:"actions"`
		} `json:"data"`
	}
	if err := json.Unmarshal(spanishResponse.Body.Bytes(), &localized); err != nil {
		t.Fatal(err)
	}
	if localized.Data.Title != "Buscar una zona horaria" || len(localized.Data.Actions) != 1 || localized.Data.Actions[0].Label != "Examinar zonas horarias" {
		t.Fatalf("Spanish homepage contract = %+v", localized.Data)
	}
}

func TestRuntimeCSSIsGeneratedWithConfigurationETag(t *testing.T) {
	s := newTestServer(t)
	req := httptest.NewRequest(http.MethodGet, "/static/css/runtime.css", nil)
	recorder := httptest.NewRecorder()
	serveTestRequest(s, recorder, req)
	if recorder.Code != http.StatusOK || !strings.Contains(recorder.Body.String(), "--toast-duration:") || recorder.Header().Get("ETag") == "" {
		t.Fatalf("runtime CSS response = %d, headers=%v, body=%s", recorder.Code, recorder.Header(), recorder.Body.String())
	}
}

func TestPublicOfflinePageHeadersIncludeVariantAndVary(t *testing.T) {
	s := newTestServer(t)
	req := httptest.NewRequest(http.MethodGet, "/server/about", nil)
	recorder := httptest.NewRecorder()
	serveTestRequest(s, recorder, req)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", recorder.Code, http.StatusOK)
	}
	if recorder.Header().Get("X-Offline-Cache") != "public" || recorder.Header().Get("X-Offline-Variant") == "" || recorder.Header().Get("Vary") != "Cookie, Accept-Language" {
		t.Fatalf("public offline headers = %v", recorder.Header())
	}
}

func TestLanguageQueryRendersTranslatedRTLPageAndLocaleCatalog(t *testing.T) {
	s := newTestServer(t)
	req := httptest.NewRequest(http.MethodGet, "/?lang=ar", nil)
	req.AddCookie(acceptedPreferenceConsentCookie())
	rec := httptest.NewRecorder()
	serveTestRequest(s, rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("Arabic home status = %d, want %d", rec.Code, http.StatusOK)
	}
	if !strings.Contains(rec.Body.String(), `lang="ar" dir="rtl"`) || !strings.Contains(rec.Body.String(), "الرئيسية") {
		t.Fatal("Arabic page did not render translated RTL navigation")
	}
	if !strings.Contains(rec.Header().Get("Set-Cookie"), "lang=ar") {
		t.Fatal("language query did not persist the selected locale")
	}
	request := httptest.NewRequest(http.MethodGet, "/locales/ar.json", nil)
	response := httptest.NewRecorder()
	serveTestRequest(s, response, request)
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"direction": "rtl"`) {
		t.Fatalf("Arabic catalog response = %d, %s", response.Code, response.Body.String())
	}
}

func TestPrivacyPageUsesRequestLanguageForTitleAndDescription(t *testing.T) {
	s := newTestServer(t)
	request := httptest.NewRequest(http.MethodGet, "/server/privacy?lang=fr", nil)
	response := httptest.NewRecorder()
	serveTestRequest(s, response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("French privacy page status = %d, want %d", response.Code, http.StatusOK)
	}
	for _, translated := range []string{
		`<h1 class="page-title">Confidentialité</h1>`,
		`Traitement des données des visiteurs par ce service.`,
	} {
		if !strings.Contains(response.Body.String(), translated) {
			t.Errorf("French privacy page is missing translated content %q", translated)
		}
	}
}

func TestMCPHelpPageUsesRequestLanguageForDefaultContent(t *testing.T) {
	s := newTestServer(t)
	request := httptest.NewRequest(http.MethodGet, "/server/help/mcp?lang=fr", nil)
	response := httptest.NewRecorder()
	serveTestRequest(s, response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("French MCP help page status = %d, want %d", response.Code, http.StatusOK)
	}
	for _, translated := range []string{
		"Chaque opération de l’API accessible avec cet identifiant est exposée sous forme d’outil.",
		"Utilisez <code>listTimezones</code> pour parcourir les enregistrements",
	} {
		if !strings.Contains(response.Body.String(), translated) {
			t.Errorf("French MCP help page is missing translated content %q", translated)
		}
	}
}

func TestStaticAssetsAreServedFromEmbeddedRoot(t *testing.T) {
	s := newTestServer(t)
	for _, test := range []struct {
		path        string
		contentType string
		contains    string
	}{
		{path: "/static/css/common.css", contentType: "text/css; charset=utf-8", contains: "--color-bg"},
		{path: "/static/css/components.css", contentType: "text/css; charset=utf-8", contains: ".page-header"},
		{path: "/static/css/public.css", contentType: "text/css; charset=utf-8", contains: ".page-home"},
		{path: "/static/js/main.js", contentType: "text/javascript; charset=utf-8", contains: "serviceWorker.register"},
		{path: "/static/js/i18n.js", contentType: "text/javascript; charset=utf-8", contains: "TimezonesLocaleReady"},
		{path: "/static/vendor/swagger-ui/swagger-ui.css", contentType: "text/css; charset=utf-8", contains: ".swagger-ui"},
	} {
		t.Run(test.path, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, test.path, nil)
			rec := httptest.NewRecorder()
			serveTestRequest(s, rec, req)
			if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != test.contentType || !strings.Contains(rec.Body.String(), test.contains) {
				t.Fatalf("asset response = %d, %q, %q", rec.Code, rec.Header().Get("Content-Type"), rec.Body.String()[:min(rec.Body.Len(), 100)])
			}
		})
	}
}

// TestPublicServerPages verifies the standard informational pages render with
// their real project content and the matching JSON endpoints respond.
func TestPublicServerPages(t *testing.T) {
	s := newHealthyTestServer(t)
	for _, path := range []string{"/server/about", "/server/help", "/server/privacy", "/server/terms", "/server/docs/swagger", "/server/docs/graphql", "/server/healthz", "/timezones/current/America/New_York", "/timezones", "/timezones/search?q=America%2FNew_York", "/timezones/random", "/timezones/offset/-5", "/timezones/abbr/EST", "/timezones/utc/America/New_York", "/timezones/value/Eastern%20Standard%20Time", "/stats", "/count"} {
		t.Run(path, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, path, nil)
			req.Header.Set("Accept", "text/html")
			rec := httptest.NewRecorder()
			serveTestRequest(s, rec, req)
			if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "<!DOCTYPE html>") {
				t.Fatalf("page response = %d, body=%s", rec.Code, rec.Body.String())
			}
			if path == "/server/docs/swagger" && (!strings.Contains(rec.Body.String(), `id="swagger-ui"`) || !strings.Contains(rec.Body.String(), "/api/v1/server/swagger")) {
				t.Fatal("Swagger page is missing its UI mount point or API spec URL")
			}
			if strings.HasPrefix(path, "/timezones") && !strings.Contains(rec.Body.String(), "IANA identifiers") && path != "/timezones/current/America/New_York" {
				t.Fatal("timezone page is missing its record content")
			}
		})
	}

	for _, path := range []string{"/api/v1/server/about", "/api/v1/server/help", "/api/v1/server/privacy", "/api/v1/server/terms", "/api/v1/server/swagger", "/api/swagger", "/api/v1/timezones/current/America/New_York"} {
		t.Run(path, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, path, nil)
			rec := httptest.NewRecorder()
			serveTestRequest(s, rec, req)
			if rec.Code != http.StatusOK {
				t.Fatalf("API response = %d, body=%s", rec.Code, rec.Body.String())
			}
		})
	}

	request := httptest.NewRequest(http.MethodGet, "/server", nil)
	response := httptest.NewRecorder()
	serveTestRequest(s, response, request)
	if response.Code != http.StatusMovedPermanently || response.Header().Get("Location") != "/server/about" {
		t.Fatalf("server landing response = %d, Location=%q", response.Code, response.Header().Get("Location"))
	}
}

func TestRemainingPublicPagesAndMetadataRoutes(t *testing.T) {
	s := newTestServer(t)
	paths := []string{
		"/server/help/mcp", "/server/dpo", "/server/security", "/server/security/policy",
		"/server/security/thanks", "/server/security/report", "/server/contact",
		"/server/preferences", "/server/preferences/sync", "/server/preferences/sync/import",
		"/server/preferences/tokens", "/manifest.json", "/sw.js", "/robots.txt",
		"/sitemap.xml", "/feed.xml", "/rss.xml", "/.well-known/llms.txt",
		"/llms.txt", "/.well-known/security.txt", "/.well-known/pgp-key.asc",
		"/api/autodiscover", "/api/healthz", "/api/healthz.txt", "/api/metrics",
		"/api/v1/", "/api/v1/server/auth/check", "/api/v1/server/help/mcp",
		"/api/v1/server/dpo", "/api/v1/server/security", "/api/v1/server/security/policy",
		"/api/v1/server/security/thanks", "/api/v1/server/contact",
		"/api/v1/server/preferences", "/api/v1/server/preferences/sync",
		"/api/v1/timezones.json", "/api/v1/timezones.txt", "/api/v1/timezones/search.txt?q=EST",
		"/api/v1/timezones/random.txt", "/api/v1/stats.txt", "/api/v1/count.txt",
		"/api/graphql", "/api/v1/server/graphql?query=%7B__typename%7D",
	}
	for _, path := range paths {
		t.Run(path, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, path, nil)
			req.Header.Set("Accept", "text/html")
			rec := httptest.NewRecorder()
			serveTestRequest(s, rec, req)
			if rec.Code >= http.StatusInternalServerError && rec.Code != http.StatusServiceUnavailable {
				t.Fatalf("GET %s = %d, body=%s", path, rec.Code, rec.Body.String())
			}
		})
	}
}

func TestOpenAPISpecDescribesMountedRoutes(t *testing.T) {
	s := newTestServer(t)
	req := httptest.NewRequest(http.MethodGet, "/api/v1/server/swagger", nil)
	rec := httptest.NewRecorder()
	serveTestRequest(s, rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("OpenAPI status = %d: %s", rec.Code, rec.Body.String())
	}
	var document struct {
		OpenAPI string `json:"openapi"`
		Paths   map[string]struct {
			Get struct {
				OperationID string `json:"operationId"`
				Parameters  []struct {
					Name string `json:"name"`
					In   string `json:"in"`
				} `json:"parameters"`
				Responses map[string]struct {
					Content map[string]struct {
						Schema struct {
							Ref string `json:"$ref"`
						} `json:"schema"`
					} `json:"content"`
				} `json:"responses"`
			} `json:"get"`
			Post struct {
				OperationID string `json:"operationId"`
			} `json:"post"`
		} `json:"paths"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &document); err != nil {
		t.Fatalf("invalid OpenAPI JSON: %v", err)
	}
	if document.OpenAPI != "3.1.0" {
		t.Errorf("OpenAPI version = %q, want 3.1.0", document.OpenAPI)
	}
	for _, route := range []string{"/timezones", "/timezones/current/{iana-id}", "/server/healthz", "/server/security/policy", "/server/security/thanks", "/server/swagger", "/server/graphql"} {
		if _, ok := document.Paths[route]; !ok {
			t.Errorf("OpenAPI document does not describe %s", route)
		}
	}
	dataRef := document.Paths["/timezones.json"].Get.Responses["200"].Content["application/json"].Schema.Ref
	if dataRef != "#/components/schemas/TimezoneDataResponse" {
		t.Errorf("/timezones.json response schema = %q", dataRef)
	}
	graphqlPath := document.Paths["/server/graphql"]
	if graphqlPath.Get.OperationID != "executeGraphQLGet" || graphqlPath.Post.OperationID != "executeGraphQL" {
		t.Errorf("GraphQL OpenAPI operations = GET %q, POST %q", graphqlPath.Get.OperationID, graphqlPath.Post.OperationID)
	}
	for _, parameter := range []string{"query", "variables", "operationName"} {
		found := false
		for _, documented := range graphqlPath.Get.Parameters {
			if documented.Name == parameter && documented.In == "query" {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("GraphQL GET OpenAPI document does not describe query parameter %q", parameter)
		}
	}
	localizedRequest := httptest.NewRequest(http.MethodGet, "/api/v1/server/swagger?lang=es", nil)
	localizedResponse := httptest.NewRecorder()
	serveTestRequest(s, localizedResponse, localizedRequest)
	var localized struct {
		Info struct {
			Description string `json:"description"`
		} `json:"info"`
		Paths map[string]map[string]struct {
			Summary string `json:"summary"`
		} `json:"paths"`
	}
	if err := json.Unmarshal(localizedResponse.Body.Bytes(), &localized); err != nil {
		t.Fatalf("decode localized OpenAPI JSON: %v", err)
	}
	if !strings.Contains(localized.Info.Description, "Datos públicos") {
		t.Errorf("OpenAPI description was not localized: %q", localized.Info.Description)
	}
	if got := localized.Paths["/timezones"]["get"].Summary; got != "Operación de API: listTimezones" {
		t.Errorf("OpenAPI operation summary = %q, want localized summary", got)
	}
}

func TestGraphQLSchemaDescriptionsUseRequestLanguage(t *testing.T) {
	s := newTestServer(t)
	schema, err := s.graphQL("es")
	if err != nil {
		t.Fatalf("build Spanish GraphQL schema: %v", err)
	}
	result := schema.Exec(context.Background(), `{ __type(name: "Timezone") { description } }`, "", nil)
	if result.Errors != nil {
		t.Fatalf("introspect Spanish GraphQL schema: %v", result.Errors)
	}
	if !strings.Contains(string(result.Data), "Registro de zona horaria") {
		t.Fatalf("GraphQL type description was not localized: %s", result.Data)
	}
}

func TestGraphQLRoutes(t *testing.T) {
	s := newTestServer(t)
	body := strings.NewReader(`{"query":"{ timezone(identifier: \"America/New_York\") { value abbr offset isdst utc } }"}`)
	canonical := httptest.NewRequest(http.MethodPost, "/api/v1/server/graphql", body)
	canonical.Header.Set("Content-Type", "application/json")
	canonicalResponse := httptest.NewRecorder()
	serveTestRequest(s, canonicalResponse, canonical)
	if canonicalResponse.Code != http.StatusOK || !strings.Contains(canonicalResponse.Body.String(), `"value":"Eastern Standard Time"`) {
		t.Fatalf("canonical GraphQL response = %d, %s", canonicalResponse.Code, canonicalResponse.Body.String())
	}

	alias := httptest.NewRequest(http.MethodPost, "/api/graphql", strings.NewReader(`{"query":"{ timezone(identifier: \"America/New_York\") { value abbr offset isdst utc } }"}`))
	alias.Header.Set("Content-Type", "application/json")
	aliasResponse := httptest.NewRecorder()
	serveTestRequest(s, aliasResponse, alias)
	if aliasResponse.Code != canonicalResponse.Code || aliasResponse.Body.String() != canonicalResponse.Body.String() {
		t.Fatalf("GraphQL alias differs: status %d, body %s; canonical status %d, body %s", aliasResponse.Code, aliasResponse.Body.String(), canonicalResponse.Code, canonicalResponse.Body.String())
	}

	query := `query FindTimezone($identifier: String!) { timezone(identifier: $identifier) { value } }`
	variables := `{"identifier":"America/New_York"}`
	getURL := func(path string) string {
		return path + "?query=" + url.QueryEscape(query) + "&variables=" + url.QueryEscape(variables) + "&operationName=FindTimezone"
	}
	getCanonical := httptest.NewRequest(http.MethodGet, getURL("/api/v1/server/graphql"), nil)
	getCanonicalResponse := httptest.NewRecorder()
	serveTestRequest(s, getCanonicalResponse, getCanonical)
	if getCanonicalResponse.Code != http.StatusOK || !strings.Contains(getCanonicalResponse.Body.String(), `"value":"Eastern Standard Time"`) {
		t.Fatalf("canonical GraphQL GET response = %d, %s", getCanonicalResponse.Code, getCanonicalResponse.Body.String())
	}
	getAlias := httptest.NewRequest(http.MethodGet, getURL("/api/graphql"), nil)
	getAliasResponse := httptest.NewRecorder()
	serveTestRequest(s, getAliasResponse, getAlias)
	if getAliasResponse.Code != getCanonicalResponse.Code || getAliasResponse.Body.String() != getCanonicalResponse.Body.String() {
		t.Fatalf("GraphQL GET alias differs: status %d, body %s; canonical status %d, body %s", getAliasResponse.Code, getAliasResponse.Body.String(), getCanonicalResponse.Code, getCanonicalResponse.Body.String())
	}
	resolverQuery := `{ timezones(offset: -5, isdst: false) { text } search(query: "Eastern") { value } currentTime(identifier: "America/New_York") { timezone currentTime utcOffset } stats { totalTimezones totalUTCEntries dstTimezones nonDSTTimezones } }`
	resolverURL := "/api/v1/server/graphql?query=" + url.QueryEscape(resolverQuery)
	resolverResponse := httptest.NewRecorder()
	serveTestRequest(s, resolverResponse, httptest.NewRequest(http.MethodGet, resolverURL, nil))
	for _, expected := range []string{"Eastern Standard Time", "America/New_York", "\"totalTimezones\":2", "\"nonDSTTimezones\":1"} {
		if !strings.Contains(resolverResponse.Body.String(), expected) {
			t.Errorf("GraphQL resolver response is missing %q: %s", expected, resolverResponse.Body.String())
		}
	}
	usage := httptest.NewRecorder()
	serveTestRequest(s, usage, httptest.NewRequest(http.MethodGet, "/api/v1/server/graphql", nil))
	if usage.Code != http.StatusOK || !strings.Contains(usage.Body.String(), "?query=") {
		t.Fatalf("GraphQL GET usage response = %d, %s", usage.Code, usage.Body.String())
	}
	badVariables := httptest.NewRecorder()
	badVariablesURL := "/api/v1/server/graphql?query=" + url.QueryEscape(query) + "&variables=" + url.QueryEscape("[")
	serveTestRequest(s, badVariables, httptest.NewRequest(http.MethodGet, badVariablesURL, nil))
	if badVariables.Code != http.StatusBadRequest {
		t.Errorf("malformed GraphQL GET variables status = %d, want 400", badVariables.Code)
	}
	mutation := httptest.NewRecorder()
	mutationRequest := httptest.NewRequest(http.MethodPost, "/api/v1/server/graphql", strings.NewReader(`{"query":"mutation { updateTimezone }"}`))
	mutationRequest.Header.Set("Content-Type", "application/json")
	serveTestRequest(s, mutation, mutationRequest)
	if mutation.Code != http.StatusOK || !strings.Contains(mutation.Body.String(), `"errors"`) {
		t.Errorf("query-only GraphQL mutation response = %d, %s", mutation.Code, mutation.Body.String())
	}

	for _, test := range []struct {
		name string
		body string
		want int
	}{
		{name: "missing content type", body: `{}`, want: http.StatusUnsupportedMediaType},
		{name: "invalid JSON", body: `{`, want: http.StatusBadRequest},
		{name: "missing query", body: `{}`, want: http.StatusBadRequest},
	} {
		t.Run(test.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, "/api/v1/server/graphql", strings.NewReader(test.body))
			if test.name != "missing content type" {
				req.Header.Set("Content-Type", "application/json")
			}
			rec := httptest.NewRecorder()
			serveTestRequest(s, rec, req)
			if rec.Code != test.want {
				t.Fatalf("status = %d, want %d: %s", rec.Code, test.want, rec.Body.String())
			}
		})
	}
}

func TestSitemapAndFeeds(t *testing.T) {
	t.Setenv("DOMAIN", "example.com")
	s := newTestServer(t)
	for _, test := range []struct {
		path        string
		contentType string
		want        []string
	}{
		{path: "/sitemap.xml", contentType: "application/xml; charset=utf-8", want: []string{"http://example.com:8080/", "/server/docs/swagger", "/server/docs/graphql", "/timezones/utc/America/New_York", "<priority>1.0</priority>", "<priority>0.7</priority>", "<priority>0.6</priority>", "<lastmod>2024-01-01</lastmod>"}},
		{path: "/feed.xml", contentType: "application/atom+xml; charset=utf-8", want: []string{"<feed", "<author>", "http://example.com:8080/feed.xml"}},
		{path: "/rss.xml", contentType: "application/rss+xml; charset=utf-8", want: []string{"<rss", "<channel>", "http://example.com:8080/rss.xml"}},
	} {
		t.Run(test.path, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, test.path, nil)
			req.Host = "example.com"
			req.RemoteAddr = "192.0.2.15:1234"
			rec := httptest.NewRecorder()
			serveTestRequest(s, rec, req)
			if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != test.contentType {
				t.Fatalf("response = %d, %q, %s", rec.Code, rec.Header().Get("Content-Type"), rec.Body.String())
			}
			for _, expected := range test.want {
				if !strings.Contains(rec.Body.String(), expected) {
					t.Errorf("response missing %q: %s", expected, rec.Body.String())
				}
			}
			if test.path == "/sitemap.xml" && strings.Contains(rec.Body.String(), "/server/healthz") {
				t.Errorf("sitemap contains an internal health route: %s", rec.Body.String())
			}
			if strings.HasSuffix(test.path, ".xml") {
				var document struct{ XMLName xml.Name }
				if err := xml.Unmarshal(rec.Body.Bytes(), &document); err != nil {
					t.Fatalf("invalid XML: %v", err)
				}
			}
			if test.path == "/feed.xml" && strings.Contains(rec.Body.String(), "<entry>") {
				t.Error("static dataset feed should not fabricate update entries")
			}
			if test.path == "/rss.xml" && strings.Contains(rec.Body.String(), "<item>") {
				t.Error("static dataset feed should not fabricate update items")
			}
		})
	}

	t.Setenv("DOMAIN", "primary.example")
	spoofedProxyReq := httptest.NewRequest(http.MethodGet, "/sitemap.xml", nil)
	spoofedProxyReq.Host = "internal.example"
	spoofedProxyReq.RemoteAddr = "192.0.2.15:1234"
	spoofedProxyReq.Header.Set("X-Forwarded-Host", "attacker.example")
	spoofedProxyReq.Header.Set("X-Forwarded-Proto", "https")
	spoofedProxyRec := httptest.NewRecorder()
	serveTestRequest(s, spoofedProxyRec, spoofedProxyReq)
	if strings.Contains(spoofedProxyRec.Body.String(), "attacker.example") || !strings.Contains(spoofedProxyRec.Body.String(), "primary.example") {
		t.Fatalf("forwarded host escaped the configured domain allow-list: %s", spoofedProxyRec.Body.String())
	}
	req := httptest.NewRequest(http.MethodGet, "/sitemap.xml", nil)
	req.Host = "untrusted.example"
	req.RemoteAddr = "192.0.2.15:1234"
	rec := httptest.NewRecorder()
	serveTestRequest(s, rec, req)
	if strings.Contains(rec.Body.String(), "untrusted.example") || !strings.Contains(rec.Body.String(), "primary.example") {
		t.Fatalf("sitemap host validation failed: %s", rec.Body.String())
	}

	s.config.Server.FQDN = ""
	proxyReq := httptest.NewRequest(http.MethodGet, "/sitemap.xml", nil)
	proxyReq.Host = "internal.example"
	proxyReq.RemoteAddr = "127.0.0.1:1234"
	proxyReq.Header.Set("X-Forwarded-Host", "public.example")
	proxyReq.Header.Set("X-Forwarded-Proto", "https")
	proxyReq.Header.Set("X-Forwarded-Port", "443")
	proxyRec := httptest.NewRecorder()
	serveTestRequest(s, proxyRec, proxyReq)
	if !strings.Contains(proxyRec.Body.String(), "https://public.example/") {
		t.Fatalf("sitemap did not honor trusted proxy URL headers: %s", proxyRec.Body.String())
	}
}

func TestRobotsSitemapUsesRequestURL(t *testing.T) {
	t.Setenv("DOMAIN", "example.com")
	s := newTestServer(t)
	req := httptest.NewRequest(http.MethodGet, "/robots.txt", nil)
	req.Host = "example.com"
	req.RemoteAddr = "192.0.2.15:1234"
	rec := httptest.NewRecorder()
	serveTestRequest(s, rec, req)
	if !strings.Contains(rec.Body.String(), "Sitemap: http://example.com:8080/sitemap.xml") {
		t.Fatalf("robots.txt missing absolute request-aware sitemap URL: %s", rec.Body.String())
	}
}

func TestHandleTimezonesAllFilters(t *testing.T) {
	s := newTestServer(t)
	for _, test := range []struct {
		path string
		want string
	}{
		{"/api/v1/timezones?offset=-5", "Eastern Standard Time"},
		{"/api/v1/timezones?isdst=true", "Pacific Standard Time"},
	} {
		req := httptest.NewRequest(http.MethodGet, test.path, nil)
		rec := httptest.NewRecorder()
		serveTestRequest(s, rec, req)
		if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), test.want) {
			t.Errorf("GET %s = %d, %s; want %q", test.path, rec.Code, rec.Body.String(), test.want)
		}
	}
}

// TestHandleHealthRoutes covers the canonical server and API health routes.
func TestHandleHealthRoutes(t *testing.T) {
	s := newHealthyTestServer(t)
	for _, path := range []string{"/server/healthz", "/api/v1/server/healthz", "/api/healthz"} {
		t.Run(path, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, path, nil)
			rec := httptest.NewRecorder()
			serveTestRequest(s, rec, req)

			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, want %d", rec.Code, http.StatusOK)
			}
			var response map[string]any
			if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
				t.Fatalf("decode health document: %v", err)
			}
			if _, wrapped := response["ok"]; wrapped {
				t.Fatal("health response must be bare, not an API envelope")
			}
			if response["status"] == nil || response["project"] == nil || response["build"] == nil || response["checks"] == nil {
				t.Fatalf("health document is missing required fields: %#v", response)
			}
		})
	}
	ordered := httptest.NewRecorder()
	serveTestRequest(s, ordered, httptest.NewRequest(http.MethodGet, "/api/v1/server/healthz", nil))
	body := ordered.Body.String()
	for _, group := range [][]string{
		{"\"project\"", "\"status\"", "\"version\"", "\"go_version\"", "\"build\"", "\"uptime\"", "\"mode\"", "\"timestamp\"", "\"features\"", "\"checks\"", "\"stats\""},
		{"\"database\"", "\"cache\"", "\"disk\"", "\"scheduler\"", "\"data_timezones\""},
	} {
		previous := -1
		for _, field := range group {
			position := strings.Index(body, field)
			if position <= previous {
				t.Fatalf("health fields are out of contract order: %s", body)
			}
			previous = position
		}
	}
	registered := s.healthChecks.Snapshot()
	if len(registered) != 1 || registered[0].Key != "data_timezones" || registered[0].Result.Status != "ok" || !registered[0].Result.Critical {
		t.Fatalf("embedded timezone health registration = %#v", registered)
	}
	canonical := httptest.NewRecorder()
	alias := httptest.NewRecorder()
	canonicalReq := httptest.NewRequest(http.MethodGet, "/api/v1/server/healthz", nil)
	aliasReq := httptest.NewRequest(http.MethodGet, "/api/healthz", nil)
	serveTestRequest(s, canonical, canonicalReq)
	serveTestRequest(s, alias, aliasReq)
	if canonical.Code != alias.Code || canonical.Header().Get("Content-Type") != alias.Header().Get("Content-Type") || canonical.Body.String() != alias.Body.String() {
		t.Fatalf("health alias differs from canonical route: alias=%d %s, canonical=%d %s", alias.Code, alias.Body.String(), canonical.Code, canonical.Body.String())
	}
}

func TestHealthReportsConfigurationConflictReason(t *testing.T) {
	s := newHealthyTestServer(t)
	cfg := s.currentConfig()
	cfg.DegradedReasons = []string{"config_conflict"}
	s.SetConfig(cfg)
	recorder := httptest.NewRecorder()
	serveTestRequest(s, recorder, httptest.NewRequest(http.MethodGet, "/api/v1/server/healthz", nil))
	var response map[string]any
	if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
		t.Fatalf("decode health response: %v", err)
	}
	if response["status"] != "degraded" {
		t.Errorf("health status = %#v, want degraded", response["status"])
	}
	reasons, ok := response["degraded_reasons"].([]any)
	if !ok || !reflect.DeepEqual(reasons, []any{"config_conflict"}) {
		t.Errorf("degraded reasons = %#v", response["degraded_reasons"])
	}
	textRecorder := httptest.NewRecorder()
	textRequest := httptest.NewRequest(http.MethodGet, "/api/v1/server/healthz.txt", nil)
	textRequest.Header.Set("Accept", "text/plain")
	serveTestRequest(s, textRecorder, textRequest)
	if !strings.Contains(textRecorder.Body.String(), "degraded_reasons: config_conflict") {
		t.Errorf("health text omitted degraded reason: %s", textRecorder.Body.String())
	}
}

func TestHealthFrontendAndAPITextFormats(t *testing.T) {
	s := newHealthyTestServer(t)
	frontend := httptest.NewRecorder()
	frontendRequest := httptest.NewRequest(http.MethodGet, "/server/healthz", nil)
	frontendRequest.Header.Set("Accept", "text/plain")
	serveTestRequest(s, frontend, frontendRequest)
	frontendText := frontend.Body.String()
	if !strings.Contains(frontendText, "Status: Healthy") || !strings.Contains(frontendText, "Database: ok") || strings.Contains(frontendText, "project.name:") {
		t.Fatalf("frontend health text does not use the human-readable layout: %s", frontendText)
	}

	api := httptest.NewRecorder()
	apiRequest := httptest.NewRequest(http.MethodGet, "/api/v1/server/healthz", nil)
	apiRequest.Header.Set("Accept", "text/plain")
	serveTestRequest(s, api, apiRequest)
	if !strings.Contains(api.Body.String(), "project.name:") || !strings.Contains(api.Body.String(), "checks.database:") {
		t.Fatalf("API health text does not use the dotted machine layout: %s", api.Body.String())
	}
}

func TestHealthTreatsMissingTimezoneDatasetAsCritical(t *testing.T) {
	s := newHealthyTestServer(t)
	s.tzService = nil
	s.RefreshHealthChecks()
	recorder := httptest.NewRecorder()
	serveTestRequest(s, recorder, httptest.NewRequest(http.MethodGet, "/api/v1/server/healthz", nil))
	var response map[string]any
	if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
		t.Fatalf("decode health document: %v", err)
	}
	checks, _ := response["checks"].(map[string]any)
	if recorder.Code != http.StatusServiceUnavailable || response["status"] != "unhealthy" || checks["data_timezones"] != "error" {
		t.Fatalf("missing timezone dataset health = %d %#v", recorder.Code, response)
	}
}

func TestHealthReportsOverlayLifecycleAndPageStatus(t *testing.T) {
	s := newHealthyTestServer(t)
	s.config.Values["server"].(map[string]any)["tor"] = map[string]any{"expose": true}
	s.config.Values["server"].(map[string]any)["metrics"] = map[string]any{"enabled": true}
	s.config.Values["server"].(map[string]any)["security"] = map[string]any{"blocklists": map[string]any{"enabled": true}}
	s.SetOverlayStatus(func() any {
		return map[string]any{"enabled": true, "running": true, "state": "running", "status": "healthy", "hostname": strings.Repeat("a", 56) + ".onion"}
	}, func() any {
		return map[string]any{"enabled": false, "running": false, "state": "no_provider", "status": "unavailable", "hostname": "", "provider": "none"}
	})
	recorder := httptest.NewRecorder()
	serveTestRequest(s, recorder, httptest.NewRequest(http.MethodGet, "/api/v1/server/healthz", nil))
	var data map[string]any
	if err := json.Unmarshal(recorder.Body.Bytes(), &data); err != nil {
		t.Fatalf("decode health document: %v", err)
	}
	features, ok := data["features"].(map[string]any)
	if !ok || features["tor"] == nil || features["i2p"] == nil {
		t.Fatalf("health features = %#v", data["features"])
	}
	if features["blocklists"] != true {
		t.Fatalf("blocklist feature must expose only its enabled state: %#v", features["blocklists"])
	}
	if _, exists := features["metrics"]; exists {
		t.Fatalf("internal metrics feature was exposed publicly: %#v", features["metrics"])
	}
	checks, ok := data["checks"].(map[string]any)
	if !ok || checks["tor"] != "ok" {
		t.Fatalf("health checks = %#v", data["checks"])
	}
	if _, exists := checks["i2p"]; exists {
		t.Fatalf("disabled I2P must not add a health check: %#v", checks)
	}
	i2p, ok := features["i2p"].(map[string]any)
	if !ok || i2p["state"] != "no_provider" || i2p["status"] != "disabled" {
		t.Fatalf("disabled I2P health contract = %#v", features["i2p"])
	}
	if data["status"] != "healthy" {
		t.Fatalf("overall health status = %v", data["status"])
	}
	page := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, "/server/healthz", nil)
	request.Header.Set("Accept", "text/html")
	serveTestRequest(s, page, request)
	if page.Code != http.StatusOK || !strings.Contains(page.Body.String(), "<title>Timezones API - Health Status</title>") || !strings.Contains(page.Body.String(), "Go version") || !strings.Contains(page.Body.String(), "Tor hidden service: healthy") || !strings.Contains(page.Body.String(), ".onion") || strings.Contains(page.Body.String(), "I2P eepsite: unavailable") {
		t.Fatalf("health page = %d, %s", page.Code, page.Body.String())
	}
}

func TestHealthHidesOverlayHostnamesUnlessExposed(t *testing.T) {
	s := newHealthyTestServer(t)
	s.config.Values["server"].(map[string]any)["tor"] = map[string]any{"expose": false}
	s.config.Values["server"].(map[string]any)["i2p"] = map[string]any{"expose": false}
	s.SetOverlayStatus(func() any {
		return map[string]any{"enabled": true, "running": true, "state": "running", "status": "healthy", "hostname": "private.onion"}
	}, func() any {
		return map[string]any{"enabled": true, "running": true, "state": "running", "status": "healthy", "hostname": "private.b32.i2p", "provider": "i2pd"}
	})
	recorder := httptest.NewRecorder()
	serveTestRequest(s, recorder, httptest.NewRequest(http.MethodGet, "/api/v1/server/healthz", nil))
	var data map[string]any
	if err := json.Unmarshal(recorder.Body.Bytes(), &data); err != nil {
		t.Fatalf("decode health document: %v", err)
	}
	features, _ := data["features"].(map[string]any)
	for _, name := range []string{"tor", "i2p"} {
		feature, _ := features[name].(map[string]any)
		if feature["hostname"] != "" {
			t.Errorf("unexposed %s hostname leaked: %#v", name, feature)
		}
	}
}

func TestHealthReportsUnavailableDatabaseAcrossFormats(t *testing.T) {
	s := newTestServer(t)
	s.SetDatabase(nil)
	for _, accept := range []string{"application/json", "text/plain", "text/html"} {
		t.Run(accept, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodGet, "/server/healthz", nil)
			request.Header.Set("Accept", accept)
			recorder := httptest.NewRecorder()
			serveTestRequest(s, recorder, request)
			if recorder.Code != http.StatusServiceUnavailable {
				t.Fatalf("health status = %d, want %d", recorder.Code, http.StatusServiceUnavailable)
			}
			switch accept {
			case "application/json":
				var data map[string]any
				if err := json.Unmarshal(recorder.Body.Bytes(), &data); err != nil {
					t.Fatalf("decode health document: %v", err)
				}
				checks, _ := data["checks"].(map[string]any)
				if data["status"] != "unhealthy" || checks["database"] != "error" {
					t.Fatalf("health response = %#v", data)
				}
			case "text/plain":
				if !strings.Contains(recorder.Body.String(), "Status: Unhealthy") || !strings.Contains(recorder.Body.String(), "Database: error") {
					t.Fatalf("health text = %q", recorder.Body.String())
				}
			case "text/html":
				if !strings.Contains(recorder.Body.String(), "unhealthy") {
					t.Fatalf("health page does not report unhealthy state: %q", recorder.Body.String())
				}
				if strings.Contains(recorder.Body.String(), "<form") {
					t.Fatalf("health page exposed a form without persistent CSRF storage: %q", recorder.Body.String())
				}
			}
		})
	}
}

func TestHealthUsesCachedDatabaseProbe(t *testing.T) {
	s := newHealthyTestServer(t)
	if err := s.db.Close(); err != nil {
		t.Fatal(err)
	}
	first := httptest.NewRecorder()
	serveTestRequest(s, first, httptest.NewRequest(http.MethodGet, "/api/v1/server/healthz", nil))
	var response map[string]any
	if err := json.Unmarshal(first.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	checks, _ := response["checks"].(map[string]any)
	if response["status"] != "healthy" || checks["database"] != "ok" {
		t.Fatalf("health request did not use cached database result: %#v", response)
	}
	if err := s.RefreshDatabaseHealth(context.Background()); err == nil {
		t.Fatal("database health refresh succeeded after closing the store")
	}
	second := httptest.NewRecorder()
	serveTestRequest(s, second, httptest.NewRequest(http.MethodGet, "/api/v1/server/healthz", nil))
	if second.Code != http.StatusServiceUnavailable {
		t.Fatalf("refreshed unhealthy database HTTP status = %d", second.Code)
	}
}

func TestHealthUsesCachedDiskProbe(t *testing.T) {
	server := newTestServer(t)
	server.SetDataDir(filepath.Join(t.TempDir(), "missing"))
	if server.diskStatus() != "error" {
		t.Fatalf("disk status after failed probe = %q, want error", server.diskStatus())
	}
	server.SetDataDir(t.TempDir())
	if server.diskStatus() != "ok" {
		t.Fatalf("disk status after successful probe = %q, want ok", server.diskStatus())
	}
}

type testCacheProbe struct {
	status string
	calls  int
}

func (probe *testCacheProbe) Probe(context.Context) error {
	probe.calls++
	if probe.status == "error" {
		return errors.New("cache unavailable")
	}
	return nil
}

func (*testCacheProbe) Close() error { return nil }

func TestHealthUsesCachedCacheProbe(t *testing.T) {
	server := newHealthyTestServer(t)
	probe := &testCacheProbe{status: "ok"}
	server.SetCacheProbe(probe)
	if probe.calls != 1 {
		t.Fatalf("startup cache probes = %d, want 1", probe.calls)
	}
	response := httptest.NewRecorder()
	serveTestRequest(server, response, httptest.NewRequest(http.MethodGet, "/api/v1/server/healthz", nil))
	if probe.calls != 1 {
		t.Fatalf("health request ran cache probe: calls=%d", probe.calls)
	}
	probe.status = "error"
	if err := server.RefreshCacheHealth(context.Background()); err == nil {
		t.Fatal("cache refresh succeeded after provider failure")
	}
	response = httptest.NewRecorder()
	serveTestRequest(server, response, httptest.NewRequest(http.MethodGet, "/api/v1/server/healthz", nil))
	var body map[string]any
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	checks, _ := body["checks"].(map[string]any)
	if checks["cache"] != "error" || body["status"] != "degraded" {
		t.Fatalf("cached cache failure status = %#v", body)
	}
}

// TestHandleManifest verifies the PWA manifest is valid JSON with expected
// fields.
func TestHandleManifest(t *testing.T) {
	s := newTestServer(t)
	req := httptest.NewRequest(http.MethodGet, "/manifest.json", nil)
	rec := httptest.NewRecorder()
	serveTestRequest(s, rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusOK)
	}
	var manifest map[string]interface{}
	if err := json.Unmarshal(rec.Body.Bytes(), &manifest); err != nil {
		t.Fatalf("failed to decode manifest: %v", err)
	}
	if manifest["name"] != "Timezones API" {
		t.Errorf("manifest name = %v, want Timezones API", manifest["name"])
	}
}

// TestHandleServiceWorker verifies the service worker script is served
// with the correct content type.
func TestHandleServiceWorker(t *testing.T) {
	s := newTestServer(t)
	req := httptest.NewRequest(http.MethodGet, "/sw.js", nil)
	rec := httptest.NewRecorder()
	serveTestRequest(s, rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusOK)
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "application/javascript") {
		t.Errorf("Content-Type = %q, want application/javascript", ct)
	}
	for _, required := range []string{
		"CACHE_NAME", "request.mode === 'navigate'", "self.clients.claim()",
		"async function fetchNavigation(request)", "return withTimeout(fetch(request), NAV_TIMEOUT_MS)",
		"self.navigator.onLine === false", "http-equiv=\"refresh\" content=\"10\"",
		"color-scheme", "unavailable_message", "escapeHTML(target)",
	} {
		if !strings.Contains(rec.Body.String(), required) {
			t.Errorf("service worker is missing %q", required)
		}
	}
	if rec.Header().Get("Cache-Control") != "no-cache" || rec.Header().Get("ETag") == "" {
		t.Errorf("service worker Cache-Control = %q", rec.Header().Get("Cache-Control"))
	}
	conditional := httptest.NewRequest(http.MethodGet, "/sw.js", nil)
	conditional.Header.Set("If-None-Match", `"stale-worker"`)
	conditionalRecorder := httptest.NewRecorder()
	serveTestRequest(s, conditionalRecorder, conditional)
	if conditionalRecorder.Code != http.StatusOK {
		t.Errorf("stale conditional service worker status = %d, want 200", conditionalRecorder.Code)
	}
	current := httptest.NewRequest(http.MethodGet, "/sw.js", nil)
	current.Header.Set("If-None-Match", rec.Header().Get("ETag"))
	currentRecorder := httptest.NewRecorder()
	serveTestRequest(s, currentRecorder, current)
	if currentRecorder.Code != http.StatusNotModified {
		t.Errorf("current conditional service worker status = %d, want 304", currentRecorder.Code)
	}
	mainJS, err := staticFS.ReadFile("static/js/main.js")
	if err != nil || !strings.Contains(string(mainJS), "navigator.serviceWorker.register(`${mainBaseURL}/sw.js`") || !strings.Contains(string(mainJS), "offline-unavailable-message") {
		t.Error("web client does not register the service worker or cache unavailable-page translations")
	}
	for _, required := range []string{"updateViaCache: 'none'", "registration.update()", "visibilitychange", "getRegistrations()", "name.startsWith('timezones-')", "content=\"required\""} {
		if !strings.Contains(string(mainJS), required) {
			t.Errorf("web client service-worker lifecycle is missing %q", required)
		}
	}
	for _, required := range []string{"theme-toggle-form", "new FormData(form)", "redirect: 'manual'", "response.type !== 'opaqueredirect'", "nextTheme(live)", "form.submit()"} {
		if !strings.Contains(string(mainJS), required) {
			t.Errorf("web client theme-toggle enhancement is missing %q", required)
		}
	}
}

// TestHandleRobotsTxt verifies the default allow rules are rendered.
func TestHandleRobotsTxt(t *testing.T) {
	s := newTestServer(t)
	req := httptest.NewRequest(http.MethodGet, "/robots.txt", nil)
	rec := httptest.NewRecorder()
	serveTestRequest(s, rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusOK)
	}
	if !strings.Contains(rec.Body.String(), "User-agent: *") {
		t.Error("robots.txt missing User-agent line")
	}
}

// TestHandleSecurityTxt covers the canonical well-known path.
func TestHandleSecurityTxt(t *testing.T) {
	s := newTestServer(t)
	for _, path := range []string{"/.well-known/security.txt"} {
		t.Run(path, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, path, nil)
			rec := httptest.NewRecorder()
			serveTestRequest(s, rec, req)

			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, want %d", rec.Code, http.StatusOK)
			}
			if !strings.Contains(rec.Body.String(), "Contact: https://github.com/apimgr/timezones/security/advisories/new") || !strings.Contains(rec.Body.String(), "Expires:") {
				t.Error("security.txt missing valid contact or expiration")
			}
		})
	}
}

// TestHandleTimezonesJSON verifies the raw embedded JSON bytes are served
// verbatim.
func TestHandleTimezonesJSON(t *testing.T) {
	s := newTestServer(t)
	req := httptest.NewRequest(http.MethodGet, "/api/v1/timezones.json", nil)
	rec := httptest.NewRecorder()
	serveTestRequest(s, rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusOK)
	}
	var envelope struct {
		OK   bool            `json:"ok"`
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &envelope); err != nil {
		t.Fatalf("decode JSON envelope: %v", err)
	}
	var got, want []timezones.Timezone
	if err := json.Unmarshal(envelope.Data, &got); err != nil {
		t.Fatalf("decode wrapped timezone records: %v", err)
	}
	if err := json.Unmarshal([]byte(fixtureJSON), &want); err != nil {
		t.Fatal(err)
	}
	if !envelope.OK || !reflect.DeepEqual(got, want) {
		t.Error("JSON response envelope data does not match the embedded dataset")
	}
}

// TestHandleTimezonesAll covers the JSON listing endpoint.
func TestHandleTimezonesAll(t *testing.T) {
	s := newTestServer(t)
	req := httptest.NewRequest(http.MethodGet, "/api/v1/timezones", nil)
	rec := httptest.NewRecorder()
	serveTestRequest(s, rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusOK)
	}
	resp := decodeAPIResponse(t, rec.Body.Bytes())
	data, ok := resp.Data.([]interface{})
	if !ok || len(data) != 2 {
		t.Errorf("Data = %v, want 2 entries", resp.Data)
	}
	if resp.Pagination == nil || resp.Pagination.Total != 2 || resp.Pagination.Page != 1 || resp.Pagination.Limit != 250 || resp.Pagination.Pages != 1 {
		t.Errorf("Pagination = %+v, want page=1 limit=250 total=2 pages=1", resp.Pagination)
	}

	pageReq := httptest.NewRequest(http.MethodGet, "/api/v1/timezones?page=2&limit=1", nil)
	pageRec := httptest.NewRecorder()
	serveTestRequest(s, pageRec, pageReq)
	pageResp := decodeAPIResponse(t, pageRec.Body.Bytes())
	pageData, ok := pageResp.Data.([]interface{})
	if !ok || len(pageData) != 1 || pageResp.Pagination == nil || pageResp.Pagination.Pages != 2 {
		t.Fatalf("paginated response = %+v, want one record and two pages", pageResp)
	}

	invalidReq := httptest.NewRequest(http.MethodGet, "/api/v1/timezones?page=0", nil)
	invalidRec := httptest.NewRecorder()
	serveTestRequest(s, invalidRec, invalidReq)
	if invalidRec.Code != http.StatusBadRequest || !strings.Contains(invalidRec.Body.String(), `"error":"BAD_REQUEST"`) {
		t.Fatalf("invalid pagination response = %d, %s", invalidRec.Code, invalidRec.Body.String())
	}
	maxInt := int(^uint(0) >> 1)
	for _, query := range []string{"?page=" + strconv.Itoa(maxInt), "?limit=" + strconv.Itoa(maxInt)} {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/timezones"+query, nil)
		rec := httptest.NewRecorder()
		serveTestRequest(s, rec, req)
		if rec.Code != http.StatusOK {
			t.Errorf("large pagination value %s returned %d: %s", query, rec.Code, rec.Body.String())
		}
	}
}

// TestHandleTimezonesAllTxt covers the plain-text listing endpoint.
func TestHandleTimezonesAllTxt(t *testing.T) {
	s := newTestServer(t)
	req := httptest.NewRequest(http.MethodGet, "/api/v1/timezones.txt", nil)
	rec := httptest.NewRecorder()
	serveTestRequest(s, rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusOK)
	}
	if !strings.Contains(rec.Body.String(), "Eastern Standard Time") {
		t.Error("plain text listing missing expected entry")
	}
}

// TestHandleTimezonesSearch covers a valid query, an empty query error, and
// the plain-text variant.
func TestHandleTimezonesSearch(t *testing.T) {
	s := newTestServer(t)

	t.Run("valid query", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/timezones/search?q=eastern", nil)
		rec := httptest.NewRecorder()
		serveTestRequest(s, rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want %d", rec.Code, http.StatusOK)
		}
		resp := decodeAPIResponse(t, rec.Body.Bytes())
		data, ok := resp.Data.([]interface{})
		if !ok || len(data) != 1 {
			t.Errorf("Data = %v, want 1 entry", resp.Data)
		}
	})

	t.Run("missing query", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/timezones/search", nil)
		rec := httptest.NewRecorder()
		serveTestRequest(s, rec, req)

		if rec.Code != http.StatusBadRequest {
			t.Fatalf("status = %d, want %d", rec.Code, http.StatusBadRequest)
		}
		resp := decodeAPIResponse(t, rec.Body.Bytes())
		if resp.OK {
			t.Error("expected Success = false")
		}
	})

	t.Run("txt variant missing query", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/timezones/search.txt", nil)
		rec := httptest.NewRecorder()
		serveTestRequest(s, rec, req)

		if rec.Code != http.StatusBadRequest {
			t.Fatalf("status = %d, want %d", rec.Code, http.StatusBadRequest)
		}
	})

	t.Run("txt variant valid query", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/timezones/search.txt?q=pacific", nil)
		rec := httptest.NewRecorder()
		serveTestRequest(s, rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want %d", rec.Code, http.StatusOK)
		}
		if !strings.Contains(rec.Body.String(), "Pacific Standard Time") {
			t.Error("txt search result missing expected entry")
		}
	})
}

// TestHandleTimezonesByOffset covers a valid offset, an invalid offset
// value, and a non-matching offset.
func TestHandleTimezonesByOffset(t *testing.T) {
	s := newTestServer(t)

	t.Run("valid offset", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/timezones/offset/-5", nil)
		rec := httptest.NewRecorder()
		serveTestRequest(s, rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want %d", rec.Code, http.StatusOK)
		}
		resp := decodeAPIResponse(t, rec.Body.Bytes())
		data, ok := resp.Data.([]interface{})
		if !ok || len(data) != 1 {
			t.Errorf("Data = %v, want 1 entry", resp.Data)
		}
	})

	t.Run("invalid offset", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/timezones/offset/notanumber", nil)
		rec := httptest.NewRecorder()
		serveTestRequest(s, rec, req)

		if rec.Code != http.StatusBadRequest {
			t.Fatalf("status = %d, want %d", rec.Code, http.StatusBadRequest)
		}
	})
}

// TestHandleTimezonesByAbbr covers matching and non-matching abbreviations.
func TestHandleTimezonesByAbbr(t *testing.T) {
	s := newTestServer(t)
	req := httptest.NewRequest(http.MethodGet, "/api/v1/timezones/abbr/EST", nil)
	rec := httptest.NewRecorder()
	serveTestRequest(s, rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusOK)
	}
	resp := decodeAPIResponse(t, rec.Body.Bytes())
	data, ok := resp.Data.([]interface{})
	if !ok || len(data) != 1 {
		t.Errorf("Data = %v, want 1 entry", resp.Data)
	}
}

// TestHandleTimezonesByUTC covers a matching and a not-found UTC
// identifier.
func TestHandleTimezonesByUTC(t *testing.T) {
	s := newTestServer(t)

	t.Run("found", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/timezones/utc/America%2FNew_York", nil)
		rec := httptest.NewRecorder()
		serveTestRequest(s, rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want %d, body=%s", rec.Code, http.StatusOK, rec.Body.String())
		}
	})

	t.Run("not found", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/timezones/utc/Nowhere", nil)
		rec := httptest.NewRecorder()
		serveTestRequest(s, rec, req)

		if rec.Code != http.StatusNotFound {
			t.Fatalf("status = %d, want %d", rec.Code, http.StatusNotFound)
		}
	})
}

// TestHandleTimezoneByValue covers a matching and a not-found value.
func TestHandleTimezoneByValue(t *testing.T) {
	s := newTestServer(t)

	t.Run("found", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/timezones/value/Eastern%20Standard%20Time", nil)
		rec := httptest.NewRecorder()
		serveTestRequest(s, rec, req)

		if rec.Code != http.StatusOK {
			t.Fatalf("status = %d, want %d, body=%s", rec.Code, http.StatusOK, rec.Body.String())
		}
	})

	t.Run("not found", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/api/v1/timezones/value/Nonexistent", nil)
		rec := httptest.NewRecorder()
		serveTestRequest(s, rec, req)

		if rec.Code != http.StatusNotFound {
			t.Fatalf("status = %d, want %d", rec.Code, http.StatusNotFound)
		}
	})
}

// TestHandleTimezonesRandom covers the versioned API and plain-text variants.
func TestHandleTimezonesRandom(t *testing.T) {
	s := newTestServer(t)
	for _, path := range []string{"/api/v1/timezones/random"} {
		t.Run(path, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, path, nil)
			rec := httptest.NewRecorder()
			serveTestRequest(s, rec, req)

			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, want %d", rec.Code, http.StatusOK)
			}
			resp := decodeAPIResponse(t, rec.Body.Bytes())
			if !resp.OK {
				t.Error("expected Success = true")
			}
		})
	}

	for _, path := range []string{"/api/v1/timezones/random.txt"} {
		t.Run(path, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, path, nil)
			rec := httptest.NewRecorder()
			serveTestRequest(s, rec, req)

			if rec.Code != http.StatusOK {
				t.Fatalf("status = %d, want %d", rec.Code, http.StatusOK)
			}
			if !strings.Contains(rec.Body.String(), "OK: Retrieved successfully") || !strings.Contains(rec.Body.String(), "value:") {
				t.Error("random.txt response missing the standard object serialization")
			}
		})
	}
}

// TestHandleTimezonesRandomEmpty verifies the not-found path when the
// service has no timezones.
func TestHandleTimezonesRandomEmpty(t *testing.T) {
	svc, err := timezones.NewService([]byte(`[]`))
	if err != nil {
		t.Fatalf("NewService() unexpected error: %v", err)
	}
	s := New(svc, config.DefaultConfig(), "127.0.0.1", "8080", "1.0.0-test", "2024-01-01", "abcdef")

	req := httptest.NewRequest(http.MethodGet, "/api/v1/timezones/random", nil)
	rec := httptest.NewRecorder()
	serveTestRequest(s, rec, req)

	if rec.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusNotFound)
	}

	req2 := httptest.NewRequest(http.MethodGet, "/api/v1/timezones/random.txt", nil)
	rec2 := httptest.NewRecorder()
	serveTestRequest(s, rec2, req2)
	if rec2.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want %d", rec2.Code, http.StatusNotFound)
	}
}

// TestHandleStats covers both the JSON and plain-text stats endpoints.
func TestHandleStats(t *testing.T) {
	s := newTestServer(t)

	req := httptest.NewRequest(http.MethodGet, "/api/v1/stats", nil)
	rec := httptest.NewRecorder()
	serveTestRequest(s, rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusOK)
	}
	resp := decodeAPIResponse(t, rec.Body.Bytes())
	stats, ok := resp.Data.(map[string]interface{})
	if !ok || stats["total_timezones"].(float64) != 2 {
		t.Errorf("Data = %v, want total_timezones=2", resp.Data)
	}

	req2 := httptest.NewRequest(http.MethodGet, "/api/v1/stats.txt", nil)
	rec2 := httptest.NewRecorder()
	serveTestRequest(s, rec2, req2)
	if rec2.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", rec2.Code, http.StatusOK)
	}
	if !strings.Contains(rec2.Body.String(), "total_timezones: 2") {
		t.Error("stats.txt missing the standard object serialization")
	}
}

// TestHandleCount covers both the JSON and plain-text count endpoints.
func TestHandleCount(t *testing.T) {
	s := newTestServer(t)

	req := httptest.NewRequest(http.MethodGet, "/api/v1/count", nil)
	rec := httptest.NewRecorder()
	serveTestRequest(s, rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusOK)
	}
	resp := decodeAPIResponse(t, rec.Body.Bytes())
	data, ok := resp.Data.(map[string]interface{})
	if !ok || data["count"].(float64) != 2 {
		t.Errorf("Data = %v, want count=2", resp.Data)
	}

	req2 := httptest.NewRequest(http.MethodGet, "/api/v1/count.txt", nil)
	rec2 := httptest.NewRecorder()
	serveTestRequest(s, rec2, req2)
	if rec2.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", rec2.Code, http.StatusOK)
	}
	if strings.TrimSpace(rec2.Body.String()) != "2" {
		t.Errorf("count.txt body = %q, want %q", rec2.Body.String(), "2")
	}
}

// TestCORSMiddleware verifies CORS headers are set and OPTIONS requests are
// short-circuited.
func TestCORSMiddleware(t *testing.T) {
	s := newTestServer(t)

	req := httptest.NewRequest(http.MethodOptions, "/api/v1/timezones", nil)
	req.Header.Set("Access-Control-Request-Method", http.MethodGet)
	rec := httptest.NewRecorder()
	serveTestRequest(s, rec, req)

	if rec.Code != http.StatusNoContent {
		t.Fatalf("OPTIONS status = %d, want %d", rec.Code, http.StatusNoContent)
	}
	if rec.Header().Get("Access-Control-Allow-Origin") != "*" {
		t.Errorf("Access-Control-Allow-Origin = %q, want *", rec.Header().Get("Access-Control-Allow-Origin"))
	}
}

// TestSecurityHeadersMiddleware verifies the standard security headers are
// present on every response.
func TestSecurityHeadersMiddleware(t *testing.T) {
	s := newTestServer(t)
	req := httptest.NewRequest(http.MethodGet, "/server/healthz", nil)
	rec := httptest.NewRecorder()
	serveTestRequest(s, rec, req)

	if rec.Header().Get("X-Frame-Options") != "DENY" {
		t.Errorf("X-Frame-Options = %q, want DENY", rec.Header().Get("X-Frame-Options"))
	}
	if rec.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Errorf("X-Content-Type-Options = %q, want nosniff", rec.Header().Get("X-Content-Type-Options"))
	}
	if rec.Header().Get("Content-Security-Policy") == "" || rec.Header().Get("Permissions-Policy") == "" {
		t.Error("security headers are missing CSP or Permissions-Policy")
	}
}

// TestNotFoundRoute verifies an unknown path returns 404 rather than
// panicking.
func TestNotFoundRoute(t *testing.T) {
	s := newTestServer(t)
	req := httptest.NewRequest(http.MethodGet, "/this-route-does-not-exist", nil)
	rec := httptest.NewRecorder()
	serveTestRequest(s, rec, req)

	if rec.Code != http.StatusNotFound {
		t.Errorf("status = %d, want %d", rec.Code, http.StatusNotFound)
	}
	if !strings.Contains(rec.Body.String(), "Return to the home page") || !strings.Contains(rec.Body.String(), "404: Not Found") {
		t.Errorf("HTML 404 did not render the error page: %s", rec.Body.String())
	}

	apiReq := httptest.NewRequest(http.MethodGet, "/api/v1/not-a-route", nil)
	apiRec := httptest.NewRecorder()
	serveTestRequest(s, apiRec, apiReq)
	if apiRec.Code != http.StatusNotFound || !strings.Contains(apiRec.Body.String(), `"error":"NOT_FOUND"`) {
		t.Errorf("API 404 = %d, %s", apiRec.Code, apiRec.Body.String())
	}
}

func TestRequestLimitResponsesUseRouteFormats(t *testing.T) {
	s := newTestServer(t)
	for _, test := range []struct {
		name     string
		path     string
		wantHTML bool
	}{
		{name: "web", path: "/" + strings.Repeat("x", maxRequestTargetBytes), wantHTML: true},
		{name: "api", path: "/api/" + strings.Repeat("x", maxRequestTargetBytes)},
	} {
		t.Run(test.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, test.path, nil)
			req.Header.Set("User-Agent", "Mozilla/5.0")
			rec := httptest.NewRecorder()
			serveTestRequest(s, rec, req)
			if rec.Code != http.StatusRequestURITooLong {
				t.Fatalf("status = %d, want %d", rec.Code, http.StatusRequestURITooLong)
			}
			if test.wantHTML && !strings.Contains(rec.Body.String(), "<!DOCTYPE html>") {
				t.Fatal("web request limit did not render the themed error page")
			}
			if !test.wantHTML && !strings.Contains(rec.Body.String(), `"error":"BAD_REQUEST"`) {
				t.Fatalf("API request limit did not return the canonical JSON error: %s", rec.Body.String())
			}
		})
	}
}
