package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestRequiredPublicDocumentsSupportGETAndHEAD(t *testing.T) {
	s := newTestServer(t)
	for _, path := range []string{
		"/robots.txt",
		"/sitemap.xml",
		"/feed.xml",
		"/rss.xml",
		"/.well-known/security.txt",
		"/.well-known/llms.txt",
		"/llms.txt",
	} {
		t.Run(path, func(t *testing.T) {
			for _, method := range []string{http.MethodGet, http.MethodHead} {
				t.Run(method, func(t *testing.T) {
					req := httptest.NewRequest(method, "https://timezones.example.test"+path, nil)
					res := httptest.NewRecorder()
					serveTestRequest(s, res, req)
					if res.Code != http.StatusOK {
						t.Fatalf("%s %s = %d, want 200: %s", method, path, res.Code, res.Body.String())
					}
					if res.Header().Get("Content-Type") == "" {
						t.Fatalf("%s %s omitted Content-Type", method, path)
					}
					if method == http.MethodHead && res.Body.Len() != 0 {
						t.Fatalf("HEAD %s returned %d body bytes", path, res.Body.Len())
					}
				})
			}
		})
	}
}

func TestRobotsTxtUsesTheServerConfiguration(t *testing.T) {
	t.Setenv("DOMAIN", "timezones.example.test")
	s := newTestServer(t)
	s.port = "443"
	s.config.WebRobots.Allow = []string{"/timezones"}
	s.config.WebRobots.Deny = []string{"/server/preferences"}
	req := httptest.NewRequest(http.MethodGet, "https://timezones.example.test/robots.txt", nil)
	rec := httptest.NewRecorder()
	serveTestRequest(s, rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /robots.txt = %d", rec.Code)
	}
	for _, line := range []string{"Allow: /timezones", "Disallow: /server/preferences", "Sitemap: https://timezones.example.test/sitemap.xml"} {
		if !strings.Contains(rec.Body.String(), line) {
			t.Errorf("robots.txt omitted %q: %s", line, rec.Body.String())
		}
	}
	if strings.Contains(rec.Body.String(), "Allow: /api") {
		t.Fatalf("robots.txt used a different config source: %s", rec.Body.String())
	}
}

func TestMachineOnlyAuthCheckHasNoWebPageOrOpenAPIDiscovery(t *testing.T) {
	s := newTestServer(t)
	pageRequest := httptest.NewRequest(http.MethodGet, "/server/auth/check", nil)
	pageRequest.Header.Set("Accept", "text/html")
	pageResponse := httptest.NewRecorder()
	serveTestRequest(s, pageResponse, pageRequest)
	if pageResponse.Code != http.StatusNotFound {
		t.Fatalf("GET /server/auth/check = %d, want 404", pageResponse.Code)
	}

	apiRequest := httptest.NewRequest(http.MethodGet, "/api/v1/server/swagger", nil)
	apiResponse := httptest.NewRecorder()
	serveTestRequest(s, apiResponse, apiRequest)
	if apiResponse.Code != http.StatusOK {
		t.Fatalf("GET OpenAPI = %d", apiResponse.Code)
	}
	var document struct {
		Paths map[string]json.RawMessage `json:"paths"`
	}
	if err := json.Unmarshal(apiResponse.Body.Bytes(), &document); err != nil {
		t.Fatalf("decode OpenAPI: %v", err)
	}
	if _, exposed := document.Paths["/server/auth/check"]; exposed {
		t.Fatal("machine-only auth check was advertised in OpenAPI")
	}
}

func TestCanonicalAPIErrorOnUnsupportedMethod(t *testing.T) {
	s := newTestServer(t)
	req := httptest.NewRequest(http.MethodPost, "/api/v1/server/auth/check", nil)
	req.Header.Set("Accept", "application/json")
	rec := httptest.NewRecorder()
	serveTestRequest(s, rec, req)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST auth check = %d, want 405", rec.Code)
	}
	if !strings.HasPrefix(rec.Header().Get("Content-Type"), "application/json") {
		t.Fatalf("Content-Type = %q, want JSON", rec.Header().Get("Content-Type"))
	}
	var response APIErrorResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
		t.Fatalf("decode canonical error: %v: %s", err, rec.Body.String())
	}
	if response.OK || response.Error != "METHOD_NOT_ALLOWED" || response.Message == "" {
		t.Fatalf("API error response = %#v", response)
	}
}
