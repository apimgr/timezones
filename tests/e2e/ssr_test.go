//go:build e2e

package e2e

import (
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"strings"
	"testing"
)

func TestTier1SSRProjectFeatures(t *testing.T) {
	cases := []struct {
		name, path, accept, contentType, contains string
		status                                    int
	}{
		{"home search", "/?q=America%2FNew_York", "text/html", "text/html", "America/New_York", 200},
		{"timezone list", "/timezones", "text/html", "text/html", "IANA identifiers", 200},
		{"search", "/timezones/search?q=America%2FNew_York", "text/html", "text/html", "America/New_York", 200},
		{"UTC offset filter", "/timezones/offset/-5", "text/html", "text/html", "UTC-05:00", 200},
		{"abbreviation lookup", "/timezones/abbr/EST", "text/html", "text/html", "Eastern Standard Time", 200},
		{"IANA lookup", "/timezones/utc/America/New_York", "text/html", "text/html", "America/New_York", 200},
		{"display name lookup", "/timezones/value/Eastern%20Standard%20Time", "text/html", "text/html", "Eastern Standard Time", 200},
		{"random timezone", "/timezones/random", "text/html", "text/html", "result-item", 200},
		{"current time", "/timezones/current/America/New_York", "text/html", "text/html", "America/New_York", 200},
		{"statistics", "/stats", "text/html", "text/html", "Timezone records", 200},
		{"count", "/count", "text/html", "text/html", "Timezone records", 200},
		{"about documentation", "/server/about", "text/html", "text/html", "About Timezones API", 200},
		{"help documentation", "/server/help", "text/html", "text/html", "API usage", 200},
		{"privacy documentation", "/server/privacy", "text/html", "text/html", "Privacy", 200},
		{"terms documentation", "/server/terms", "text/html", "text/html", "Terms", 200},
		{"Swagger documentation", "/server/docs/swagger", "text/html", "text/html", `id="swagger-ui"`, 200},
		{"GraphQL documentation", "/server/docs/graphql", "text/html", "text/html", `id="graphql-query"`, 200},
		{"unknown page", "/e2e-not-a-route", "text/html", "text/html", "404:", 404},
		{"timezone JSON", "/api/v1/timezones/utc/America/New_York", "application/json", "application/json", `"America/New_York"`, 200},
		{"timezone plain text", "/api/v1/timezones/utc/America/New_York", "text/plain", "text/plain", "America/New_York", 200},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req, err := http.NewRequest(http.MethodGet, baseURL()+tc.path, nil)
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Accept", tc.accept)
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			body, err := io.ReadAll(resp.Body)
			if err != nil {
				t.Fatal(err)
			}
			if resp.StatusCode != tc.status {
				t.Fatalf("status=%d, want %d; body=%s", resp.StatusCode, tc.status, body)
			}
			if !strings.Contains(strings.ToLower(resp.Header.Get("Content-Type")), tc.contentType) {
				t.Fatalf("Content-Type=%q", resp.Header.Get("Content-Type"))
			}
			if !strings.Contains(string(body), tc.contains) {
				t.Fatalf("response does not contain %q", tc.contains)
			}
			if tc.accept == "text/html" {
				for _, required := range []string{"<!DOCTYPE html>", "<title>", `lang="en"`, `<meta charset="UTF-8">`, `name="viewport"`, "</html>"} {
					if !strings.Contains(string(body), required) {
						t.Errorf("SSR document missing %q", required)
					}
				}
			}
		})
	}
}

func TestTier1SSRDoesNotLinkToUnconfiguredDocsHost(t *testing.T) {
	cases := []struct {
		name, path, accept string
	}{
		{"about page", "/server/about", "text/html"},
		{"about API", "/api/v1/server/about", "application/json"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			request, err := http.NewRequest(http.MethodGet, baseURL()+tc.path, nil)
			if err != nil {
				t.Fatal(err)
			}
			request.Header.Set("Accept", tc.accept)
			response, err := http.DefaultClient.Do(request)
			if err != nil {
				t.Fatal(err)
			}
			defer response.Body.Close()
			body, err := io.ReadAll(response.Body)
			if err != nil {
				t.Fatal(err)
			}
			if response.StatusCode != http.StatusOK {
				t.Fatalf("status=%d, want %d; body=%s", response.StatusCode, http.StatusOK, body)
			}
			if strings.Contains(strings.ToLower(string(body)), "readthedocs.io") {
				t.Fatalf("response advertises an unavailable documentation host: %s", body)
			}
		})
	}
}

func TestTier1TimezoneAPIEndpoints(t *testing.T) {
	paths := []string{
		"/api/v1/timezones", "/api/v1/timezones.json", "/api/v1/timezones/search?q=New_York",
		"/api/v1/timezones/offset/-5", "/api/v1/timezones/abbr/EST",
		"/api/v1/timezones/utc/America/New_York", "/api/v1/timezones/value/Eastern%20Standard%20Time",
		"/api/v1/timezones/random", "/api/v1/timezones/current/America/New_York",
		"/api/v1/stats", "/api/v1/count",
	}
	for _, path := range paths {
		t.Run(path, func(t *testing.T) {
			resp, err := http.Get(baseURL() + path)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("status=%d", resp.StatusCode)
			}
		})
	}
}

func TestTier1GraphQLGETQueriesAndUsage(t *testing.T) {
	query := `query Lookup($identifier: String!) { timezone(identifier: $identifier) { value } }`
	parameters := url.Values{
		"query":         {query},
		"variables":     {`{"identifier":"America/New_York"}`},
		"operationName": {"Lookup"},
	}
	for _, path := range []string{"/api/v1/server/graphql", "/api/graphql"} {
		t.Run(path, func(t *testing.T) {
			req, err := http.NewRequest(http.MethodGet, baseURL()+path+"?"+parameters.Encode(), nil)
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Accept", "application/json")
			resp, err := http.DefaultClient.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			body, err := io.ReadAll(resp.Body)
			if err != nil {
				t.Fatal(err)
			}
			if resp.StatusCode != http.StatusOK || !strings.Contains(resp.Header.Get("Content-Type"), "application/json") || !strings.Contains(string(body), "Eastern Standard Time") {
				t.Fatalf("GraphQL GET status=%d content-type=%q body=%s", resp.StatusCode, resp.Header.Get("Content-Type"), body)
			}
		})
	}
	for _, path := range []string{"/api/v1/server/graphql", "/api/graphql"} {
		t.Run(path+" usage", func(t *testing.T) {
			resp, err := http.Get(baseURL() + path)
			if err != nil {
				t.Fatal(err)
			}
			defer resp.Body.Close()
			body, err := io.ReadAll(resp.Body)
			if err != nil {
				t.Fatal(err)
			}
			if resp.StatusCode != http.StatusOK || !strings.Contains(string(body), "?query=") {
				t.Fatalf("GraphQL usage status=%d body=%s", resp.StatusCode, body)
			}
		})
	}
}

func TestTier1ThemeFormCSRF(t *testing.T) {
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	client := &http.Client{Jar: jar, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	request, err := http.NewRequest(http.MethodGet, baseURL()+"/", nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Accept", "text/html")
	resp, err := client.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	body, err := io.ReadAll(resp.Body)
	resp.Body.Close()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(body), `name="csrf_token"`) {
		t.Fatal("server-rendered preference form has no CSRF field")
	}
	var token string
	for _, cookie := range jar.Cookies(mustURL(t, baseURL())) {
		if cookie.Name == "csrf_token" {
			token = cookie.Value
		}
	}
	if token == "" {
		t.Fatal("home page did not set a CSRF cookie")
	}
	invalid, err := http.NewRequest(http.MethodPost, baseURL()+"/server/preferences", strings.NewReader("theme=light&csrf_token=invalid"))
	if err != nil {
		t.Fatal(err)
	}
	invalid.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	invalidResp, err := client.Do(invalid)
	if err != nil {
		t.Fatal(err)
	}
	invalidResp.Body.Close()
	if invalidResp.StatusCode != http.StatusForbidden {
		t.Fatalf("invalid CSRF status=%d, want 403", invalidResp.StatusCode)
	}
	consent, err := http.NewRequest(http.MethodPost, baseURL()+"/server/consent", strings.NewReader(url.Values{"choice": {"accept"}, "csrf_token": {token}}.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	consent.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	consentResp, err := client.Do(consent)
	if err != nil {
		t.Fatal(err)
	}
	consentResp.Body.Close()
	if consentResp.StatusCode != http.StatusSeeOther {
		t.Fatalf("consent status=%d, want 303", consentResp.StatusCode)
	}
	valid, err := http.NewRequest(http.MethodPost, baseURL()+"/server/preferences", strings.NewReader(url.Values{"theme": {"light"}, "csrf_token": {token}}.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	valid.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	validResp, err := client.Do(valid)
	if err != nil {
		t.Fatal(err)
	}
	validResp.Body.Close()
	if validResp.StatusCode != http.StatusSeeOther {
		t.Fatalf("valid CSRF status=%d, want 303", validResp.StatusCode)
	}
	var theme string
	for _, cookie := range jar.Cookies(mustURL(t, baseURL())) {
		if cookie.Name == "theme" {
			theme = cookie.Value
		}
	}
	if theme != "light" {
		t.Fatalf("accepted theme preference cookie=%q, want light", theme)
	}
}

func mustURL(t *testing.T, value string) *url.URL {
	t.Helper()
	parsed, err := url.Parse(value)
	if err != nil {
		t.Fatal(err)
	}
	return parsed
}
