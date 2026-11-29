package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestMetricsAPIRouteContracts(t *testing.T) {
	s := newMetricsTestServer(t)
	setMetricsTestValue(s.config.Values, []string{"server", "metrics", "root", "enabled"}, true)
	if route, ok := s.routeFor(http.MethodGet, "/api/v1/server/metrics"); !ok || !route.Internal {
		t.Fatalf("metrics route metadata = %+v, found=%t; want internal route", route, ok)
	}

	tests := []struct {
		name        string
		method      string
		path        string
		token       string
		status      int
		contentType string
		bodyHas     string
		apiError    string
	}{
		{
			name: "versioned canonical route", method: http.MethodGet, path: "/api/v1/server/metrics",
			token: "mtr_prometheus_secret", status: http.StatusOK,
			contentType: "text/plain; version=0.0.4", bodyHas: "timezones_app_info",
		},
		{
			name: "unversioned alias", method: http.MethodGet, path: "/api/metrics",
			token: "mtr_prometheus_secret", status: http.StatusOK,
			contentType: "text/plain; version=0.0.4", bodyHas: "timezones_app_info",
		},
		{
			name: "root scraper alias", method: http.MethodGet, path: "/metrics",
			token: "mtr_prometheus_secret", status: http.StatusOK,
			contentType: "text/plain; version=0.0.4", bodyHas: "timezones_app_info",
		},
		{
			name: "missing bearer token", method: http.MethodGet, path: "/api/v1/server/metrics",
			status: http.StatusUnauthorized, contentType: "application/json", apiError: "UNAUTHORIZED",
		},
		{
			name: "query token is not accepted", method: http.MethodGet,
			path:   "/api/v1/server/metrics?token=mtr_prometheus_secret",
			status: http.StatusUnauthorized, contentType: "application/json", apiError: "UNAUTHORIZED",
		},
		{
			name: "wrong HTTP method", method: http.MethodPost, path: "/api/v1/server/metrics",
			token: "mtr_prometheus_secret", status: http.StatusMethodNotAllowed,
			contentType: "application/json", apiError: "METHOD_NOT_ALLOWED",
		},
		{
			name: "unknown service", method: http.MethodGet, path: "/api/v1/server/metrics/unknown",
			token: "mtr_prometheus_secret", status: http.StatusNotFound,
			contentType: "application/json", apiError: "NOT_FOUND",
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			request := httptest.NewRequest(test.method, test.path, nil)
			request.Header.Set("Accept", "application/json")
			if test.token != "" {
				request.Header.Set("Authorization", "Bearer "+test.token)
			}
			recorder := httptest.NewRecorder()
			s.Router().ServeHTTP(recorder, request)

			if recorder.Code != test.status {
				t.Fatalf("status = %d, want %d: %s", recorder.Code, test.status, recorder.Body.String())
			}
			if got := recorder.Header().Get("Content-Type"); !strings.HasPrefix(got, test.contentType) {
				t.Fatalf("content type = %q, want prefix %q", got, test.contentType)
			}
			if test.bodyHas != "" && !strings.Contains(recorder.Body.String(), test.bodyHas) {
				t.Fatalf("body does not contain %q: %s", test.bodyHas, recorder.Body.String())
			}
			if test.status == http.StatusUnauthorized {
				if recorder.Header().Get("WWW-Authenticate") == "" {
					t.Fatal("unauthorized metrics response omitted WWW-Authenticate")
				}
				if strings.Contains(recorder.Body.String(), "mtr_prometheus_secret") {
					t.Fatal("unauthorized metrics response exposed the submitted token")
				}
			}
			if test.apiError != "" {
				var response APIErrorResponse
				if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
					t.Fatalf("API error body is not JSON: %v: %s", err, recorder.Body.String())
				}
				if response.OK || response.Error != test.apiError || response.Message == "" {
					t.Fatalf("API error response = %#v, want code %q", response, test.apiError)
				}
			}
		})
	}
}
