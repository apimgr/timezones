// Package health stores ordered, cached health checks for public health endpoints.
package health

import (
	"errors"
	"sync"
)

// Check evaluates one registered dependency and returns its public health state.
type Check func() string

// Result is the public-safe state and aggregation policy for a registered check.
type Result struct {
	Status   string
	Critical bool
}

type registration struct {
	key      string
	critical bool
	check    Check
}

// Registry preserves registration order and caches results independently from
// health requests. Call Refresh from a scheduler or after a data reload.
type Registry struct {
	mu            sync.RWMutex
	registrations []registration
	byKey         map[string]int
	results       map[string]Result
}

// NewRegistry creates an empty health registry.
func NewRegistry() *Registry {
	return &Registry{byKey: make(map[string]int), results: make(map[string]Result)}
}

// Register adds a stable public check key once. Re-registering a key replaces
// its callback without changing its position.
func (r *Registry) Register(key string, critical bool, check Check) error {
	if r == nil || !validKey(key) || check == nil {
		return errors.New("health check requires a stable key and callback")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if index, ok := r.byKey[key]; ok {
		r.registrations[index] = registration{key: key, critical: critical, check: check}
		return nil
	}
	r.byKey[key] = len(r.registrations)
	r.registrations = append(r.registrations, registration{key: key, critical: critical, check: check})
	return nil
}

// Refresh runs registered checks and atomically replaces the cached snapshot.
func (r *Registry) Refresh() {
	if r == nil {
		return
	}
	r.mu.RLock()
	registrations := append([]registration(nil), r.registrations...)
	r.mu.RUnlock()
	results := make(map[string]Result, len(registrations))
	for _, item := range registrations {
		status := item.check()
		if status != "ok" && status != "degraded" && status != "error" {
			status = "error"
		}
		results[item.key] = Result{Status: status, Critical: item.critical}
	}
	r.mu.Lock()
	r.results = results
	r.mu.Unlock()
}

// Snapshot returns cached results in registration order.
func (r *Registry) Snapshot() []struct {
	Key    string
	Result Result
} {
	if r == nil {
		return nil
	}
	r.mu.RLock()
	defer r.mu.RUnlock()
	snapshot := make([]struct {
		Key    string
		Result Result
	}, 0, len(r.registrations))
	for _, item := range r.registrations {
		if result, ok := r.results[item.key]; ok {
			snapshot = append(snapshot, struct {
				Key    string
				Result Result
			}{Key: item.key, Result: result})
		}
	}
	return snapshot
}

func validKey(key string) bool {
	if key == "" {
		return false
	}
	for _, char := range key {
		if (char >= 'a' && char <= 'z') || (char >= '0' && char <= '9') || char == '_' {
			continue
		}
		return false
	}
	return true
}
