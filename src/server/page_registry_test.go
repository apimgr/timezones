package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestRegisteredPagesDriveHelpAndPreferencesHubs(t *testing.T) {
	s := newTestServer(t)

	for _, test := range []struct {
		path string
		want []string
	}{
		{path: "/server/help", want: []string{"/server/help/mcp"}},
		{path: "/server/preferences", want: []string{"/server/preferences/tokens", "/server/preferences/sync"}},
	} {
		request := httptest.NewRequest(http.MethodGet, test.path, nil)
		request.Header.Set("Accept", "text/html")
		response := httptest.NewRecorder()
		serveTestRequest(s, response, request)
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s status = %d", test.path, response.Code)
		}
		for _, path := range test.want {
			if count := strings.Count(response.Body.String(), `href="`+path+`"`); count != 1 {
				t.Errorf("GET %s link count for %s = %d, want 1", test.path, path, count)
			}
		}
	}

	request := httptest.NewRequest(http.MethodGet, "/api/v1/server/help", nil)
	response := httptest.NewRecorder()
	serveTestRequest(s, response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/server/help status = %d", response.Code)
	}
	if !strings.Contains(response.Body.String(), `"pages":[{"title":"Model Context Protocol","path":"/server/help/mcp"`) {
		t.Fatalf("help API page list is missing or out of sync: %s", response.Body.String())
	}
}

func TestRegisteredPreferencePagesAreExcludedFromSitemap(t *testing.T) {
	s := newTestServer(t)
	for _, path := range []string{"/server/preferences/tokens", "/server/preferences/sync", "/server/contact"} {
		if !registeredPageSitemapExcluded(s, path) {
			t.Errorf("registered page %s is not excluded from the sitemap", path)
		}
	}
	if registeredPageSitemapExcluded(s, "/server/help/mcp") {
		t.Fatal("public help page should remain eligible for the sitemap")
	}
	foundContact := false
	for _, route := range s.routeRegistry().Routes() {
		if route.Path == "/server/contact" && (route.Listed || route.Sitemap) {
			t.Fatalf("contact form is listed or sitemap eligible: %+v", route)
		}
		if route.Path == "/server/contact" {
			foundContact = true
		}
	}
	if !foundContact {
		t.Fatal("contact form route is missing from the route registry")
	}
}
