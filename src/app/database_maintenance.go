package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/apimgr/timezones/src/config"
	"github.com/apimgr/timezones/src/database"
)

const databaseRetryInterval = 30 * time.Second

var errDatabaseRecovered = errors.New("database recovered; restarting application")

type databaseMaintenanceState struct {
	mu       sync.RWMutex
	store    *database.Store
	reason   string
	attempts int
	next     time.Time
	remote   bool
}

func (state *databaseMaintenanceState) payload() map[string]any {
	state.mu.RLock()
	defer state.mu.RUnlock()
	data := map[string]any{
		"status":      "maintenance",
		"checks":      map[string]string{"database": "error"},
		"maintenance": map[string]any{"reason": state.reason, "attempts": state.attempts, "next_attempt": state.next.UTC().Format(time.RFC3339)},
	}
	if state.remote {
		fallback := false
		if state.store != nil {
			status := state.store.MirrorStatus()
			fallback = status == database.MirrorDegraded || status == database.MirrorReconnecting || status == database.MirrorSyncing
		}
		data["features"] = map[string]any{"database": map[string]bool{"fallback": fallback}}
	}
	return map[string]any{
		"ok": false,
		"data": data,
	}
}

func waitForDatabaseRecovery(ctx context.Context, runtimeConfig Config, cfg *config.Config, store *database.Store, retry func() (*database.Store, error)) error {
	port := strings.TrimSpace(runtimeConfig.Port)
	if port == "" {
		port = strings.TrimSpace(os.Getenv("PORT"))
	}
	if port == "" && cfg != nil {
		port = strings.TrimSpace(cfg.Server.Port)
	}
	if port == "" {
		if isApplicationContainer() {
			port = "80"
		} else {
			var err error
			port, err = randomUnusedPort()
			if err != nil {
				return fmt.Errorf("select maintenance listener port: %w", err)
			}
		}
	}
	address := strings.TrimSpace(runtimeConfig.Address)
	if address == "" {
		address = strings.TrimSpace(os.Getenv("LISTEN"))
	}
	if address == "" && cfg != nil {
		address = strings.TrimSpace(cfg.Server.Address)
	}
	if address == "" {
		address = "[::]"
	}
	ports, err := parseListenerPorts(port)
	if err != nil {
		return fmt.Errorf("invalid maintenance listener port: %w", err)
	}
	listeners := make([]net.Listener, 0, len(ports))
	if runtimeConfig.Listener != nil {
		listeners = append(listeners, runtimeConfig.Listener)
	} else {
		for _, current := range ports {
			listener, listenErr := net.Listen("tcp", net.JoinHostPort(normalizeListenAddress(address), current))
			if listenErr != nil {
				for _, opened := range listeners {
					_ = opened.Close()
				}
				return fmt.Errorf("bind maintenance listener: %w", listenErr)
			}
			listeners = append(listeners, listener)
		}
	}
	driver, _ := cfg.Server.Database["driver"].(string)
	state := &databaseMaintenanceState{store: store, reason: "Database connection failed; check the database settings and restart after correcting them.", next: time.Now().UTC().Add(databaseRetryInterval), remote: strings.EqualFold(driver, "libsql") || strings.EqualFold(driver, "turso")}
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/server/healthz" || r.URL.Path == "/server/healthz.txt" {
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.WriteHeader(http.StatusServiceUnavailable)
			_ = json.NewEncoder(w).Encode(state.payload())
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = fmt.Fprint(w, "<!doctype html><html lang=\"en\"><meta charset=\"utf-8\"><meta name=\"viewport\" content=\"width=device-width,initial-scale=1\"><title>Maintenance</title><main><h1>Database maintenance</h1><p>The database is unavailable. The server is retrying automatically.</p><p>Check the database settings and restart after correcting them.</p></main></html>")
	})
	servers := make([]*http.Server, 0, len(listeners))
	for _, listener := range listeners {
		server := &http.Server{Handler: handler, ReadHeaderTimeout: 10 * time.Second}
		servers = append(servers, server)
		go func(server *http.Server, listener net.Listener) {
			if serveErr := server.Serve(listener); serveErr != nil && !errors.Is(serveErr, http.ErrServerClosed) {
				log.Printf("WARN: database maintenance listener stopped: %v", serveErr)
			}
		}(server, listener)
	}
	if runtimeConfig.Ready != nil {
		close(runtimeConfig.Ready)
	}
	defer func() {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		for _, server := range servers {
			_ = server.Shutdown(shutdownCtx)
		}
		for _, listener := range listeners {
			_ = listener.Close()
		}
		state.mu.Lock()
		if state.store != nil {
			_ = state.store.Close()
		}
		state.mu.Unlock()
	}()
	ticker := time.NewTicker(time.Second)
	retryTicker := time.NewTicker(databaseRetryInterval)
	defer ticker.Stop()
	defer retryTicker.Stop()
	for {
		state.mu.RLock()
		currentStore := state.store
		state.mu.RUnlock()
		if currentStore != nil && currentStore.MirrorStatus() != database.MirrorMaintenance {
			return errDatabaseRecovered
		}
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			continue
		case <-retryTicker.C:
			state.mu.Lock()
			state.attempts++
			state.next = time.Now().UTC().Add(databaseRetryInterval)
			state.mu.Unlock()
			if currentStore != nil {
				continue
			}
			candidate, openErr := retry()
			if openErr != nil {
				log.Printf("WARN: database retry failed; remaining in maintenance mode")
				continue
			}
			state.mu.Lock()
			state.store = candidate
			state.mu.Unlock()
		}
	}
}
