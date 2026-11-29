package server

import (
	"bufio"
	"context"
	"crypto/subtle"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/apimgr/timezones/src/paths"
	"github.com/go-chi/chi/v5"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

var metricsStartedAt = time.Now()

var serverMetrics = newServerMetrics()

type serverMetricsBundle struct {
	registry          *prometheus.Registry
	registerer        prometheus.Registerer
	requests          *prometheus.CounterVec
	duration          *prometheus.HistogramVec
	requestSize       *prometheus.HistogramVec
	responseSize      *prometheus.HistogramVec
	active            prometheus.Gauge
	appInfo           *prometheus.GaugeVec
	appUptime         prometheus.Gauge
	appStart          prometheus.Gauge
	timezoneCount     prometheus.Gauge
	dbOpen            prometheus.Gauge
	dbInUse           prometheus.Gauge
	requestsTotal     prometheus.CounterFunc
	requests24h       prometheus.Gauge
	contactBlocked    *prometheus.CounterVec
	mu                sync.Mutex
	contactLast       map[string]uint64
	goRegistered      bool
	procRegistered    bool
	inFlight          atomic.Int64
	requestTotalValue atomic.Int64
}

func newServerMetrics() *serverMetricsBundle {
	registry := prometheus.NewRegistry()
	registerer := prometheus.WrapRegistererWithPrefix(paths.ProjectName+"_", registry)
	bundle := &serverMetricsBundle{
		registry:       registry,
		registerer:     registerer,
		requests:       prometheus.NewCounterVec(prometheus.CounterOpts{Name: "http_requests_total", Help: "Total HTTP requests processed."}, []string{"method", "path", "status"}),
		duration:       prometheus.NewHistogramVec(prometheus.HistogramOpts{Name: "http_request_duration_seconds", Help: "HTTP request latency in seconds.", Buckets: []float64{0.001, 0.005, 0.01, 0.025, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10}}, []string{"method", "path"}),
		requestSize:    prometheus.NewHistogramVec(prometheus.HistogramOpts{Name: "http_request_size_bytes", Help: "HTTP request body size in bytes.", Buckets: []float64{100, 1000, 10000, 100000, 1000000, 10000000}}, []string{"method", "path"}),
		responseSize:   prometheus.NewHistogramVec(prometheus.HistogramOpts{Name: "http_response_size_bytes", Help: "HTTP response body size in bytes.", Buckets: []float64{100, 1000, 10000, 100000, 1000000, 10000000}}, []string{"method", "path"}),
		active:         prometheus.NewGauge(prometheus.GaugeOpts{Name: "http_active_requests", Help: "Number of active HTTP requests."}),
		appInfo:        prometheus.NewGaugeVec(prometheus.GaugeOpts{Name: "app_info", Help: "Application build information."}, []string{"version", "commit", "build_date", "go_version"}),
		appUptime:      prometheus.NewGauge(prometheus.GaugeOpts{Name: "app_uptime_seconds", Help: "Application uptime in seconds."}),
		appStart:       prometheus.NewGauge(prometheus.GaugeOpts{Name: "app_start_timestamp", Help: "Application start time as a Unix timestamp."}),
		timezoneCount:  prometheus.NewGauge(prometheus.GaugeOpts{Name: "timezone_records_total", Help: "Number of bundled timezone records."}),
		dbOpen:         prometheus.NewGauge(prometheus.GaugeOpts{Name: "db_connections_open", Help: "Number of open connections in the database read pool."}),
		dbInUse:        prometheus.NewGauge(prometheus.GaugeOpts{Name: "db_connections_in_use", Help: "Number of database read-pool connections currently in use."}),
		requests24h:    prometheus.NewGauge(prometheus.GaugeOpts{Name: "requests_24h", Help: "Persisted eligible HTTP requests in the rolling 24-hour window."}),
		contactBlocked: prometheus.NewCounterVec(prometheus.CounterOpts{Name: "contact_blocked_total", Help: "Contact submissions blocked by antispam reason."}, []string{"reason"}),
		contactLast:    make(map[string]uint64),
	}
	bundle.requestsTotal = prometheus.NewCounterFunc(prometheus.CounterOpts{Name: "requests_total", Help: "Persisted total eligible HTTP requests since database creation."}, func() float64 { return float64(bundle.requestTotalValue.Load()) })
	registerer.MustRegister(bundle.requests, bundle.duration, bundle.requestSize, bundle.responseSize, bundle.active, bundle.appInfo, bundle.appUptime, bundle.appStart, bundle.timezoneCount, bundle.dbOpen, bundle.dbInUse, bundle.requestsTotal, bundle.requests24h, bundle.contactBlocked)
	return bundle
}

func (s *Server) handleMetrics(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Robots-Tag", "noindex, nofollow")
	w.Header().Set("Referrer-Policy", "no-referrer")
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		respondError(w, http.StatusMethodNotAllowed, "Only GET is supported")
		return
	}
	if !configBoolAt(s.config.Values, "server", "metrics", "enabled") {
		respondError(w, http.StatusNotFound, "Metrics endpoint not found")
		return
	}
	if isRootMetricsAlias(r.URL.Path) && !configBoolAt(s.config.Values, "server", "metrics", "root", "enabled") {
		respondError(w, http.StatusNotFound, "Metrics endpoint not found")
		return
	}
	service := metricsServiceFromPath(r.URL.Path)
	if service == "" {
		respondError(w, http.StatusNotFound, "Metrics service not found")
		return
	}
	if !s.metricsAuthorized(r, service) {
		w.Header().Set("WWW-Authenticate", `Bearer realm="metrics"`)
		respondError(w, http.StatusUnauthorized, "Metrics authentication required")
		return
	}
	s.updateServerMetrics()
	switch service {
	case "prometheus":
		w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
		promhttp.HandlerFor(serverMetrics.registry, promhttp.HandlerOpts{DisableCompression: true}).ServeHTTP(w, r)
	case "grafana":
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_ = json.NewEncoder(w).Encode(grafanaImport())
	case "loki":
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_ = json.NewEncoder(w).Encode(map[string]any{"streams": []any{}})
	}
}

func isRootMetricsAlias(path string) bool {
	path = strings.TrimSuffix(path, "/")
	return path == "/metrics" || strings.HasPrefix(path, "/metrics/")
}

func metricsServiceFromPath(path string) string {
	path = strings.TrimSuffix(path, "/")
	if path == "" {
		return ""
	}
	last := path[strings.LastIndex(path, "/")+1:]
	if last == "metrics" {
		return "prometheus"
	}
	switch last {
	case "prometheus", "grafana", "loki":
		return last
	default:
		return ""
	}
}

func (s *Server) metricsAuthorized(r *http.Request, service string) bool {
	if configBoolAt(s.config.Values, "server", "metrics", "auth", "allow_unauthenticated") {
		return true
	}
	expected := configStringAt(s.config.Values, "server", "metrics", "auth", "tokens", service)
	if expected == "" {
		return false
	}
	header := strings.TrimSpace(r.Header.Get("Authorization"))
	parts := strings.Fields(header)
	if len(parts) != 2 || !strings.EqualFold(parts[0], "Bearer") {
		return false
	}
	provided := parts[1]
	return len(expected) == len(provided) && subtle.ConstantTimeCompare([]byte(expected), []byte(provided)) == 1
}

func (s *Server) updateServerMetrics() {
	serverMetrics.appInfo.Reset()
	serverMetrics.appInfo.WithLabelValues(s.version, s.commit, s.buildDate, runtime.Version()).Set(1)
	serverMetrics.appUptime.Set(time.Since(metricsStartedAt).Seconds())
	serverMetrics.appStart.Set(float64(metricsStartedAt.Unix()))
	if s.tzService != nil {
		serverMetrics.timezoneCount.Set(float64(s.tzService.Count()))
	}
	if s.db != nil {
		total, rolling := s.db.CachedRequestMetrics()
		serverMetrics.requestTotalValue.Store(total)
		serverMetrics.requests24h.Set(float64(rolling))
		_ = s.db.Read(context.Background(), func(_ context.Context, db *sql.DB) error {
			pool := db.Stats()
			serverMetrics.dbOpen.Set(float64(pool.OpenConnections))
			serverMetrics.dbInUse.Set(float64(pool.InUse))
			return nil
		})
	}
	serverMetrics.syncContactBlocked()
	serverMetrics.registerOptionalCollectors(
		configBoolAt(s.config.Values, "server", "metrics", "include_runtime"),
		configBoolAt(s.config.Values, "server", "metrics", "include_system"),
	)
}

func (m *serverMetricsBundle) syncContactBlocked() {
	for reason, total := range ContactBlockedMetrics() {
		m.mu.Lock()
		previous := m.contactLast[reason]
		if total > previous {
			m.contactBlocked.WithLabelValues(reason).Add(float64(total - previous))
			m.contactLast[reason] = total
		}
		m.mu.Unlock()
	}
}

func (m *serverMetricsBundle) registerOptionalCollectors(includeRuntime, includeSystem bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if includeRuntime && !m.goRegistered {
		if err := m.registerer.Register(collectors.NewGoCollector()); err == nil {
			m.goRegistered = true
		}
	}
	if includeSystem && !m.procRegistered {
		if err := m.registerer.Register(collectors.NewProcessCollector(collectors.ProcessCollectorOpts{})); err == nil {
			m.procRegistered = true
		}
	}
}

func (s *Server) metricsMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		excluded := metricsExcludedPath(r.URL.Path)
		serverMetrics.active.Inc()
		serverMetrics.inFlight.Add(1)
		defer serverMetrics.active.Dec()
		defer serverMetrics.inFlight.Add(-1)
		started := time.Now()
		method := normalizedMetricMethod(r.Method)
		body := &metricRequestBody{ReadCloser: r.Body}
		if r.Body != nil {
			r.Body = body
		}
		writer := &metricResponseWriter{ResponseWriter: w}
		next.ServeHTTP(writer, r)
		if excluded {
			return
		}
		path := s.normalizedMetricPath(r)
		status := writer.status
		if status == 0 {
			status = http.StatusOK
		}
		labels := []string{method, path}
		serverMetrics.requests.WithLabelValues(method, path, strconv.Itoa(status)).Inc()
		serverMetrics.duration.WithLabelValues(labels...).Observe(time.Since(started).Seconds())
		serverMetrics.requestSize.WithLabelValues(labels...).Observe(float64(body.bytes.Load()))
		serverMetrics.responseSize.WithLabelValues(labels...).Observe(float64(writer.size))
		if s.db != nil {
			s.db.RecordHTTPRequest(time.Now())
		}
	})
}

func metricsExcludedPath(path string) bool {
	path = strings.TrimSuffix(path, "/")
	if path == "/metrics" || strings.HasPrefix(path, "/metrics/") || strings.Contains(path, "/server/metrics") {
		return true
	}
	return strings.HasSuffix(path, "/healthz") || strings.HasSuffix(path, "/healthz.txt")
}

func normalizedMetricMethod(method string) string {
	switch method {
	case http.MethodGet, http.MethodPost, http.MethodPut, http.MethodDelete, http.MethodPatch, http.MethodOptions, http.MethodHead:
		return method
	default:
		return "OTHER"
	}
}

func (s *Server) normalizedMetricPath(r *http.Request) string {
	routeContext := chi.RouteContext(r.Context())
	if routeContext == nil {
		return "unmatched"
	}
	pattern := routeContext.RoutePattern()
	if pattern == "" {
		return "unmatched"
	}
	if version := s.config.Server.APIVersion; version != "" {
		pattern = strings.Replace(pattern, "/api/"+version, "/api/{api_version}", 1)
	}
	for {
		start := strings.IndexByte(pattern, '{')
		if start < 0 {
			break
		}
		end := strings.IndexByte(pattern[start:], '}')
		if end < 0 {
			break
		}
		pattern = pattern[:start] + ":id" + pattern[start+end+1:]
	}
	return pattern
}

func grafanaImport() map[string]any {
	prefix := paths.ProjectName + "_"
	queries := []struct{ title, expr string }{
		{"HTTP requests", prefix + "http_requests_total"},
		{"Persisted requests", prefix + "requests_total"},
		{"Requests in the last 24 hours", prefix + "requests_24h"},
		{"HTTP latency", prefix + "http_request_duration_seconds_bucket"},
		{"Database connections", prefix + "db_connections_open"},
		{"Scheduler tasks", prefix + "scheduler_tasks_total"},
		{"System memory", prefix + "system_memory_used_bytes"},
		{"Timezone records", prefix + "timezone_records_total"},
		{"Contact blocked", prefix + "contact_blocked_total"},
	}
	panels := make([]map[string]any, 0, len(queries))
	for index, query := range queries {
		panels = append(panels, map[string]any{
			"id": index + 1, "title": query.title, "type": "timeseries",
			"datasource": map[string]any{"type": "prometheus", "uid": "${datasource}"},
			"gridPos":    map[string]int{"h": 8, "w": 12, "x": (index % 2) * 12, "y": (index / 2) * 8},
			"targets":    []map[string]any{{"expr": query.expr, "refId": "A"}},
		})
	}
	return map[string]any{
		"dashboard": map[string]any{
			"id": nil, "uid": paths.ProjectName + "-metrics", "title": paths.ProjectName + " Metrics",
			"schemaVersion": 39, "version": 1, "refresh": "30s", "panels": panels,
			"templating": map[string]any{"list": []map[string]any{{"name": "datasource", "type": "datasource", "query": "prometheus", "pluginId": "prometheus", "current": map[string]any{"text": "Prometheus", "value": "Prometheus"}}}},
		},
		"overwrite": true, "folderId": 0, "inputs": []any{},
	}
}

type metricRequestBody struct {
	io.ReadCloser
	bytes atomic.Int64
}

func (b *metricRequestBody) Read(p []byte) (int, error) {
	if b.ReadCloser == nil {
		return 0, io.EOF
	}
	n, err := b.ReadCloser.Read(p)
	b.bytes.Add(int64(n))
	return n, err
}

type metricResponseWriter struct {
	http.ResponseWriter
	status int
	size   int64
}

func (w *metricResponseWriter) WriteHeader(status int) {
	if w.status != 0 {
		return
	}
	w.status = status
	w.ResponseWriter.WriteHeader(status)
}

func (w *metricResponseWriter) Write(value []byte) (int, error) {
	if w.status == 0 {
		w.WriteHeader(http.StatusOK)
	}
	n, err := w.ResponseWriter.Write(value)
	w.size += int64(n)
	return n, err
}

func (w *metricResponseWriter) Flush() {
	if w.status == 0 {
		w.WriteHeader(http.StatusOK)
	}
	if flusher, ok := w.ResponseWriter.(http.Flusher); ok {
		flusher.Flush()
	}
}

func (w *metricResponseWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	hijacker, ok := w.ResponseWriter.(http.Hijacker)
	if !ok {
		return nil, nil, errors.New("response writer does not support hijacking")
	}
	return hijacker.Hijack()
}

func (w *metricResponseWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
