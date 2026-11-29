package app

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestI2POverlayStripsVisitorHeadersAndUsesSharedClientIdentity(t *testing.T) {
	var remote string
	var forwarded string
	var custom string
	handler := i2pOverlayHandler(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		remote = r.RemoteAddr
		forwarded = r.Header.Get("X-Forwarded-Host")
		custom = r.Header.Get("X-I2P-Destination")
	}))
	request := httptest.NewRequest(http.MethodGet, "http://site.b32.i2p/", nil)
	request.RemoteAddr = "127.0.0.1:12345"
	request.Header.Set("X-Forwarded-Host", "spoofed.example")
	request.Header.Set("X-Real-IP", "192.0.2.1")
	request.Header.Set("X-Original-Host", "spoofed.example")
	request.Header.Set("Forwarded", "host=spoofed.example")
	request.Header.Set("X-I2P-Destination", "secret")
	handler.ServeHTTP(httptest.NewRecorder(), request)
	if remote != "i2p:global" || forwarded != "" || custom != "" {
		t.Fatalf("I2P edge state = remote %q, forwarded %q, custom %q", remote, forwarded, custom)
	}
}
