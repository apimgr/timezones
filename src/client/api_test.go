package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"
)

func TestAPIClientEncodesURLAndSetsIdentity(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.EscapedPath() != "/api/v1/timezones/utc/America%2FNew_York" {
			t.Errorf("escaped path = %q", r.URL.EscapedPath())
		}
		if got := r.URL.Query().Get("q"); got != "A & B+%" {
			t.Errorf("decoded query = %q", got)
		}
		if got := r.Header.Get("User-Agent"); got != "timezones-cli/"+Version {
			t.Errorf("User-Agent = %q", got)
		}
		if got := r.Header.Get("Authorization"); got != "Bearer test-token" {
			t.Errorf("Authorization = %q", got)
		}
		if got := r.Header.Get("Accept"); got != "application/json" {
			t.Errorf("Accept = %q", got)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"data":{"value":"New York"}}`))
	}))
	defer server.Close()

	client := newAPIClient(server.URL, "v1", "test-token", time.Second, 0, 0)
	data, code, err := client.get(context.Background(), "/timezones/utc/America%2FNew_York", url.Values{"q": {"A & B+%"}})
	if err != nil || code != 0 {
		t.Fatalf("get() = (%s, %d, %v)", data, code, err)
	}
	var value map[string]string
	if err := json.Unmarshal(data, &value); err != nil || value["value"] != "New York" {
		t.Fatalf("response data = %s, error = %v", data, err)
	}
}

func TestAPIClientRecordsRequestDetails(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("X-Request-ID", "req_example")
		_, _ = w.Write([]byte(`{"ok":true,"data":[]}`))
	}))
	defer server.Close()

	client := newAPIClient(server.URL, "v1", "", time.Second, 0, 0)
	if _, _, err := client.get(context.Background(), "/timezones", nil); err != nil {
		t.Fatal(err)
	}
	if client.lastRequest.server != server.URL || client.lastRequest.requestID != "req_example" || client.lastRequest.elapsed < 0 {
		t.Fatalf("request details = %#v", client.lastRequest)
	}
}

func TestAPIClientMapsHTTPFailuresToExitCodes(t *testing.T) {
	cases := []struct {
		status int
		code   int
	}{
		{http.StatusBadRequest, 65},
		{http.StatusNotFound, 66},
		{http.StatusUnauthorized, 77},
		{http.StatusForbidden, 77},
	}
	for _, test := range cases {
		t.Run(http.StatusText(test.status), func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(test.status)
				_, _ = w.Write([]byte(`{"ok":false,"error":"FAILED","message":"request failed"}`))
			}))
			defer server.Close()
			client := newAPIClient(server.URL, "v1", "", time.Second, 0, 0)
			_, code, err := client.get(context.Background(), "/timezones/random", nil)
			if err == nil || code != test.code {
				t.Fatalf("get() code=%d err=%v, want code %d and an error", code, err, test.code)
			}
		})
	}
}

func TestAPIClientSendsJSONForTokenManagement(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/v1/server/preferences/tokens" {
			t.Errorf("request = %s %s", r.Method, r.URL.Path)
		}
		if got := r.Header.Get("Content-Type"); got != "application/json" {
			t.Errorf("Content-Type = %q", got)
		}
		var payload map[string]string
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Errorf("decode payload: %v", err)
		}
		if payload["name"] != "automation" {
			t.Errorf("payload = %#v", payload)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"ok":true,"data":{"linked_token":"own_secret"}}`))
	}))
	defer server.Close()
	client := newAPIClient(server.URL, "v1", "owner-token", time.Second, 0, 0)
	_, code, err := client.request(context.Background(), http.MethodPost, "/server/preferences/tokens", nil, map[string]string{"name": "automation"})
	if err != nil || code != 0 {
		t.Fatalf("request() code=%d err=%v", code, err)
	}
}
