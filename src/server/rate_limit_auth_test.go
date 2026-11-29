package server

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestRateLimitMiddlewarePadsUnauthorizedResponses(t *testing.T) {
	server := newTestServer(t)
	handler := server.rateLimitMiddleware(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
	}))
	request := httptest.NewRequest(http.MethodGet, "/protected", nil)
	request.RemoteAddr = "192.0.2.10:12345"
	response := httptest.NewRecorder()

	started := time.Now()
	handler.ServeHTTP(response, request)

	if response.Code != http.StatusUnauthorized {
		t.Fatalf("unauthorized response status = %d, want %d", response.Code, http.StatusUnauthorized)
	}
	if elapsed := time.Since(started); elapsed < authFailureResponseFloor {
		t.Fatalf("unauthorized response took %s, want at least %s", elapsed, authFailureResponseFloor)
	}
}

func TestAuthStatusWriterForwardsResponseCapabilities(t *testing.T) {
	response := httptest.NewRecorder()
	writer := &authStatusWriter{ResponseWriter: response}

	if _, err := io.Copy(writer, strings.NewReader("streamed response")); err != nil {
		t.Fatalf("copy through response writer: %v", err)
	}
	if err := http.NewResponseController(writer).Flush(); err != nil {
		t.Fatalf("flush through response writer: %v", err)
	}
	if got := response.Body.String(); got != "streamed response" {
		t.Fatalf("response body = %q, want streamed response", got)
	}
	if !response.Flushed {
		t.Fatal("response writer did not forward Flush")
	}
	if writer.Unwrap() != response {
		t.Fatal("response writer did not expose its underlying writer")
	}
}
