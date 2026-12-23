package server

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/json"
	"expvar"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/apimgr/timezones/src/database"
	"github.com/go-chi/chi/v5"
)

func (s *Server) requireOperatorToken(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !s.allowTokenStrict(w, r, tokenStrictKey(r, "")) {
			return
		}
		if s.db == nil {
			parts := strings.Fields(r.Header.Get("Authorization"))
			current := s.currentConfig()
			if len(parts) == 2 && strings.EqualFold(parts[0], "Bearer") && current != nil {
				configured := configStringAt(current.Values, "server", "token")
				providedHash, configuredHash := sha256.Sum256([]byte(parts[1])), sha256.Sum256([]byte(configured))
				if configured != "" && subtle.ConstantTimeCompare(providedHash[:], configuredHash[:]) == 1 {
					next.ServeHTTP(w, r)
					return
				}
			}
			debugUnauthorized(w)
			return
		}
		identity, err := authenticateOwnerRequest(r, s, false)
		if err != nil {
			if err == database.ErrTokenNotFound {
				debugUnauthorized(w)
			} else {
				respondError(w, http.StatusServiceUnavailable, "Credential storage is unavailable")
			}
			return
		}
		if identity.Kind != "operator" {
			w.Header().Set("Cache-Control", "no-store")
			respondError(w, http.StatusForbidden, "Operator token required")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func debugUnauthorized(w http.ResponseWriter) {
	w.Header().Set("WWW-Authenticate", "Bearer")
	w.Header().Set("Cache-Control", "no-store")
	respondError(w, http.StatusUnauthorized, "Operator token required")
}

func (s *Server) handleDebugVars(w http.ResponseWriter, _ *http.Request) {
	variables := make(map[string]any)
	expvar.Do(func(value expvar.KeyValue) {
		if value.Key == "cmdline" {
			variables[value.Key] = []string{debugBinaryName()}
			return
		}
		var decoded any
		if err := json.Unmarshal([]byte(value.Value.String()), &decoded); err != nil {
			variables[value.Key] = sanitizeDebugValue(value.Value.String(), value.Key)
			return
		}
		variables[value.Key] = sanitizeDebugValue(decoded, value.Key)
	})
	writeDebugJSON(w, http.StatusOK, variables)
}

func (s *Server) handleDebugCmdline(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write([]byte(debugBinaryName() + "\x00"))
}

func debugBinaryName() string {
	name := filepath.Base(os.Args[0])
	if name == "." || name == string(filepath.Separator) || name == "" {
		return "timezones"
	}
	return name
}

func (s *Server) handleDebugConfig(w http.ResponseWriter, _ *http.Request) {
	config := s.currentConfig()
	if config == nil {
		writeDebugJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "Configuration is unavailable"})
		return
	}
	writeDebugJSON(w, http.StatusOK, sanitizeDebugValue(config.Values, ""))
}

func sanitizeDebugValue(value any, key string) any {
	if isDebugSecretKey(key) {
		if value == nil || value == "" {
			return value
		}
		return "********"
	}
	switch typed := value.(type) {
	case map[string]any:
		result := make(map[string]any, len(typed))
		for name, child := range typed {
			result[name] = sanitizeDebugValue(child, name)
		}
		return result
	case []any:
		result := make([]any, len(typed))
		for index, child := range typed {
			result[index] = sanitizeDebugValue(child, key)
		}
		return result
	case string:
		parsed, err := url.Parse(typed)
		if err == nil && parsed.User != nil && parsed.User.String() != "" {
			parsed.User = url.UserPassword("********", "********")
			return parsed.String()
		}
		return typed
	default:
		return value
	}
}

func isDebugSecretKey(key string) bool {
	key = strings.ToLower(strings.ReplaceAll(strings.ReplaceAll(key, "-", "_"), ".", "_"))
	for _, fragment := range []string{"token", "password", "secret", "credential", "private_key", "api_key", "dns_credentials", "encryption_key", "signing_key"} {
		if strings.Contains(key, fragment) {
			return true
		}
	}
	return false
}

func (s *Server) handleDebugRoutes(w http.ResponseWriter, _ *http.Request) {
	routes := make([]map[string]string, 0)
	err := chi.Walk(s.router, func(method, route string, _ http.Handler, _ ...func(http.Handler) http.Handler) error {
		routes = append(routes, map[string]string{"method": method, "route": route})
		return nil
	})
	if err != nil {
		respondError(w, http.StatusInternalServerError, "Failed to list routes")
		return
	}
	writeDebugJSON(w, http.StatusOK, map[string]any{"count": len(routes), "routes": routes})
}

func (s *Server) handleDebugCache(w http.ResponseWriter, _ *http.Request) {
	config := s.currentConfig()
	enabled := config != nil && configBoolAt(config.Values, "server", "cache", "enabled")
	status := "disabled"
	if enabled {
		status = "statistics_unavailable"
	}
	writeDebugJSON(w, http.StatusOK, map[string]any{"enabled": enabled, "status": status})
}

func (s *Server) handleDebugDB(w http.ResponseWriter, _ *http.Request) {
	if s.db == nil {
		writeDebugJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "Database is unavailable"})
		return
	}
	var stats sql.DBStats
	if err := s.db.Read(context.Background(), func(_ context.Context, db *sql.DB) error {
		stats = db.Stats()
		return nil
	}); err != nil {
		writeDebugJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "Database statistics are unavailable"})
		return
	}
	writeDebugJSON(w, http.StatusOK, map[string]any{
		"open_connections":    stats.OpenConnections,
		"in_use":              stats.InUse,
		"idle":                stats.Idle,
		"wait_count":          stats.WaitCount,
		"wait_duration_ms":    stats.WaitDuration.Milliseconds(),
		"max_idle_closed":     stats.MaxIdleClosed,
		"max_lifetime_closed": stats.MaxLifetimeClosed,
	})
}

func (s *Server) handleDebugScheduler(w http.ResponseWriter, _ *http.Request) {
	if s.db == nil {
		writeDebugJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "Scheduler storage is unavailable"})
		return
	}
	tasks, err := s.db.SchedulerTasks(context.Background())
	if err != nil {
		writeDebugJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "Scheduler status is unavailable"})
		return
	}
	writeDebugJSON(w, http.StatusOK, map[string]any{"count": len(tasks), "tasks": tasks})
}

func (s *Server) handleDebugMemory(w http.ResponseWriter, _ *http.Request) {
	var stats runtime.MemStats
	runtime.ReadMemStats(&stats)
	writeDebugJSON(w, http.StatusOK, map[string]any{
		"alloc_mb":       stats.Alloc / 1024 / 1024,
		"total_alloc_mb": stats.TotalAlloc / 1024 / 1024,
		"sys_mb":         stats.Sys / 1024 / 1024,
		"heap_objects":   stats.HeapObjects,
		"num_gc":         stats.NumGC,
		"goroutines":     runtime.NumGoroutine(),
	})
}

func (s *Server) handleDebugGoroutines(w http.ResponseWriter, _ *http.Request) {
	buffer := make([]byte, 1024*1024)
	length := runtime.Stack(buffer, true)
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(buffer[:length])
}

func (s *Server) handleDebugError500(w http.ResponseWriter, r *http.Request) {
	s.renderPageError(w, r, http.StatusInternalServerError, "Internal Server Error", "A deterministic debug error was requested.")
}

func (s *Server) handleDebugComponents(w http.ResponseWriter, r *http.Request) {
	data, err := s.pageControlsReadOnly(w, r)
	if err != nil {
		s.renderPageError(w, r, http.StatusInternalServerError, "Internal Server Error", "The component gallery could not be prepared.")
		return
	}
	data["Page"], data["Title"] = "debug-components", "Component gallery"
	data["GalleryVariants"] = []struct {
		Theme     string
		Direction string
	}{{"light", "ltr"}, {"light", "rtl"}, {"dark", "ltr"}, {"dark", "rtl"}}
	if err := renderTemplate(w, "base.html", data); err != nil {
		s.renderPageError(w, r, http.StatusInternalServerError, "Internal Server Error", "The component gallery could not be displayed.")
	}
}

func writeDebugJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Robots-Tag", "noindex, nofollow")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}
