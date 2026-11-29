package server

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestTrustedProxyChainWalkUsesRightmostUntrustedHop(t *testing.T) {
	s := newTestServer(t)
	serverValues := s.config.Values["server"].(map[string]any)
	serverValues["trusted_proxies"].(map[string]any)["additional"] = []any{"198.51.100.0/24"}
	tests := []struct {
		name, peer, forwarded, want string
	}{
		{"untrusted left value ignored", "10.0.0.1:80", "1.2.3.4, 203.0.113.9", "203.0.113.9"},
		{"trusted intermediary skipped", "10.0.0.1:80", "203.0.113.9, 198.51.100.7", "203.0.113.9"},
		{"invalid rightmost hop falls back to peer", "10.0.0.1:80", "203.0.113.9, unknown", "10.0.0.1"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodGet, "/", nil)
			request.RemoteAddr = test.peer
			request.Header.Set("X-Forwarded-For", test.forwarded)
			response := httptest.NewRecorder()
			var got string
			s.realIPMiddleware(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { got = r.RemoteAddr })).ServeHTTP(response, request)
			if got != test.want {
				t.Fatalf("resolved client = %q, want %q", got, test.want)
			}
		})
	}
}

func TestTrustedProxyGateIgnoresHeadersFromUntrustedPeerAndSupportsForwarded(t *testing.T) {
	s := newTestServer(t)
	request := httptest.NewRequest(http.MethodGet, "/", nil)
	request.RemoteAddr = "203.0.113.10:80"
	request.Header.Set("X-Forwarded-For", "192.0.2.8")
	got := ""
	s.realIPMiddleware(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { got = r.RemoteAddr })).ServeHTTP(httptest.NewRecorder(), request)
	if got != request.RemoteAddr {
		t.Fatalf("untrusted peer was rewritten to %q", got)
	}

	request = httptest.NewRequest(http.MethodGet, "/", nil)
	request.RemoteAddr = "10.0.0.1:80"
	request.Header.Set("Forwarded", `for=203.0.113.22, for="[2001:db8::6]:4711"`)
	got = ""
	s.realIPMiddleware(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { got = r.RemoteAddr })).ServeHTTP(httptest.NewRecorder(), request)
	if got != "2001:db8::6" {
		t.Fatalf("Forwarded resolution = %q, want 2001:db8::6", got)
	}
}
