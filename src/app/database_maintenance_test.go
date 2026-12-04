package app

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"testing"
	"time"

	"github.com/apimgr/timezones/src/config"
	"github.com/apimgr/timezones/src/database"
)

func TestDatabaseMaintenanceHealthEndpointStaysAvailable(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ready := make(chan struct{})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	result := make(chan error, 1)
	go func() {
		result <- waitForDatabaseRecovery(ctx, Config{Listener: listener, Ready: ready}, config.DefaultConfig(), nil, func() (*database.Store, error) {
			return nil, errors.New("still unavailable")
		})
	}()
	select {
	case <-ready:
	case <-time.After(2 * time.Second):
		t.Fatal("maintenance listener did not become ready")
	}
	response, err := http.Get("http://" + listener.Addr().String() + "/server/healthz")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("health status=%d, want %d", response.StatusCode, http.StatusServiceUnavailable)
	}
	var payload struct {
		Data struct {
			Status      string `json:"status"`
			Checks      map[string]string `json:"checks"`
			Maintenance map[string]any `json:"maintenance"`
		} `json:"data"`
	}
	if err := json.NewDecoder(response.Body).Decode(&payload); err != nil {
		t.Fatal(err)
	}
	if payload.Data.Status != "maintenance" || payload.Data.Checks["database"] != "error" || payload.Data.Maintenance["reason"] == "" {
		t.Fatalf("maintenance health payload=%+v", payload.Data)
	}
	cancel()
	select {
	case err := <-result:
		if err != nil {
			t.Fatalf("maintenance server stopped with error: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("maintenance server did not stop after cancellation")
	}
}
