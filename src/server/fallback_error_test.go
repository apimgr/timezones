package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestRenderFallbackErrorHonorsContentNegotiation(t *testing.T) {
	tests := []struct {
		name        string
		accept      string
		contentType string
		contains    []string
	}{
		{
			name:        "HTML",
			accept:      "text/html",
			contentType: "text/html; charset=utf-8",
			contains:    []string{"<!doctype html>", "<main>", "<h1>404 Not Found</h1>", `href="/">Home</a>`},
		},
		{
			name:        "JSON",
			accept:      "application/json",
			contentType: "application/json",
			contains:    []string{"\"ok\":false", "\"error\":\"SERVER_ERROR\"", "\"message\":\"Not Found\""},
		},
		{
			name:        "plain text",
			accept:      "text/plain",
			contentType: "text/plain; charset=utf-8",
			contains:    []string{"Not Found", "Home: /"},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodGet, "/missing", nil)
			request.Header.Set("Accept", test.accept)
			response := httptest.NewRecorder()

			renderFallbackError(response, request, http.StatusNotFound)

			if response.Code != http.StatusNotFound {
				t.Fatalf("status = %d, want %d", response.Code, http.StatusNotFound)
			}
			if got := response.Header().Get("Content-Type"); got != test.contentType {
				t.Fatalf("content type = %q, want %q", got, test.contentType)
			}
			for _, fragment := range test.contains {
				if !strings.Contains(response.Body.String(), fragment) {
					t.Errorf("response %q does not contain %q", response.Body.String(), fragment)
				}
			}
			if test.name == "JSON" {
				var payload APIErrorResponse
				if err := json.Unmarshal(response.Body.Bytes(), &payload); err != nil {
					t.Fatalf("decode fallback JSON: %v", err)
				}
				if payload.OK || payload.Error != "SERVER_ERROR" || payload.Message != http.StatusText(http.StatusNotFound) {
					t.Fatalf("fallback JSON = %#v", payload)
				}
			}
		})
	}
}
