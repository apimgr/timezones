package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"
	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
)

func setMetricsTestValue(values map[string]any, path []string, value any) {
	current := values
	for _, name := range path[:len(path)-1] {
		next, ok := current[name].(map[string]any)
		if !ok {
			next = make(map[string]any)
			current[name] = next
		}
		current = next
	}
	current[path[len(path)-1]] = value
}

func newMetricsTestServer(t *testing.T) *Server {
	t.Helper()
	s := newTestServer(t)
	setMetricsTestValue(s.config.Values, []string{"server", "metrics", "enabled"}, true)
	setMetricsTestValue(s.config.Values, []string{"server", "metrics", "auth", "tokens", "prometheus"}, "mtr_prometheus_secret")
	setMetricsTestValue(s.config.Values, []string{"server", "metrics", "auth", "tokens", "grafana"}, "mtr_grafana_secret")
	setMetricsTestValue(s.config.Values, []string{"server", "metrics", "auth", "tokens", "loki"}, "mtr_loki_secret")
	return s
}

func TestMetricsRequireIndependentBearerTokens(t *testing.T) {
	s := newMetricsTestServer(t)
	for _, test := range []struct {
		name, path, token string
		status            int
	}{
		{name: "missing", path: "/server/metrics", status: http.StatusUnauthorized},
		{name: "wrong service token", path: "/server/metrics/grafana", token: "mtr_prometheus_secret", status: http.StatusUnauthorized},
		{name: "query token", path: "/server/metrics?token=mtr_prometheus_secret", status: http.StatusUnauthorized},
		{name: "prometheus", path: "/server/metrics", token: "mtr_prometheus_secret", status: http.StatusOK},
	} {
		t.Run(test.name, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			request := httptest.NewRequest(http.MethodGet, test.path, nil)
			if test.token != "" {
				request.Header.Set("Authorization", "Bearer "+test.token)
			}
			s.handleMetrics(recorder, request)
			if recorder.Code != test.status {
				t.Fatalf("status = %d, want %d: %s", recorder.Code, test.status, recorder.Body.String())
			}
			if test.status == http.StatusUnauthorized && strings.Contains(recorder.Body.String(), "mtr_") {
				t.Fatal("authentication response exposed a token")
			}
			if test.name == "prometheus" {
				if !strings.Contains(recorder.Header().Get("Content-Type"), "text/plain") {
					t.Fatalf("content type = %q", recorder.Header().Get("Content-Type"))
				}
				if !strings.Contains(recorder.Body.String(), "timezones_app_info") {
					t.Fatalf("Prometheus response is missing app info: %s", recorder.Body.String())
				}
			}
		})
	}
}

func TestMetricsServiceRepresentations(t *testing.T) {
	s := newMetricsTestServer(t)
	for _, test := range []struct {
		path, token, contentType string
		validate                 func(*testing.T, []byte)
	}{
		{
			path: "/api/v1/server/metrics/grafana", token: "mtr_grafana_secret", contentType: "application/json",
			validate: func(t *testing.T, body []byte) {
				var response struct {
					Dashboard struct {
						Panels []json.RawMessage `json:"panels"`
					} `json:"dashboard"`
				}
				if err := json.Unmarshal(body, &response); err != nil || len(response.Dashboard.Panels) == 0 {
					t.Fatalf("invalid Grafana import JSON or empty panels: err=%v body=%s", err, body)
				}
			},
		},
		{
			path: "/api/metrics/loki", token: "mtr_loki_secret", contentType: "application/json",
			validate: func(t *testing.T, body []byte) {
				var response struct {
					Streams []json.RawMessage `json:"streams"`
				}
				if err := json.Unmarshal(body, &response); err != nil {
					t.Fatalf("invalid Loki response: %v", err)
				}
			},
		},
	} {
		t.Run(test.path, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			request := httptest.NewRequest(http.MethodGet, test.path, nil)
			request.Header.Set("Authorization", "Bearer "+test.token)
			s.handleMetrics(recorder, request)
			if recorder.Code != http.StatusOK {
				t.Fatalf("status = %d: %s", recorder.Code, recorder.Body.String())
			}
			if !strings.Contains(recorder.Header().Get("Content-Type"), test.contentType) {
				t.Fatalf("content type = %q", recorder.Header().Get("Content-Type"))
			}
			test.validate(t, recorder.Body.Bytes())
		})
	}
}

func TestMetricsMiddlewareNormalizesAndExcludesPaths(t *testing.T) {
	s := newMetricsTestServer(t)
	router := chi.NewRouter()
	router.Use(s.metricsMiddleware)
	router.Get("/items/{itemID}", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusCreated) })
	before := testCounterValue(serverMetrics.requests, "GET", "/items/:id", "201")
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/items/12345", nil))
	after := testCounterValue(serverMetrics.requests, "GET", "/items/:id", "201")
	if recorder.Code != http.StatusCreated || after != before+1 {
		t.Fatalf("normalized route metric = %v -> %v, response status=%d", before, after, recorder.Code)
	}
	beforeHealth := testCounterValue(serverMetrics.requests, "GET", "unmatched", "200")
	recorder = httptest.NewRecorder()
	s.metricsMiddleware(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })).ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/api/v1/server/healthz", nil))
	if afterHealth := testCounterValue(serverMetrics.requests, "GET", "unmatched", "200"); afterHealth != beforeHealth {
		t.Fatalf("health probe was counted as an HTTP request: %v -> %v", beforeHealth, afterHealth)
	}
}

func testCounterValue(counter *prometheus.CounterVec, labels ...string) float64 {
	metric := &dto.Metric{}
	if err := counter.WithLabelValues(labels...).Write(metric); err != nil || metric.GetCounter() == nil {
		return 0
	}
	return metric.GetCounter().GetValue()
}
