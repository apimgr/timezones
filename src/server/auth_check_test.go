package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"github.com/apimgr/timezones/src/database"
)

func TestAuthCheckOperatorAndInvalidCredentials(t *testing.T) {
	s := newTestServer(t)
	store, err := database.Open(context.Background(), database.Options{Driver: "sqlite", Path: filepath.Join(t.TempDir(), "server.db")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	s.SetDatabase(store)
	values := s.config.Values
	serverValues := values["server"].(map[string]any)
	serverValues["token"] = "operator-secret"
	for _, tc := range []struct {
		name, authorization string
		status              int
		kind                string
	}{
		{name: "operator", authorization: "Bearer operator-secret", status: http.StatusOK, kind: "operator"},
		{name: "invalid", authorization: "Bearer wrong", status: http.StatusUnauthorized},
		{name: "missing", status: http.StatusUnauthorized},
	} {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/api/v1/server/auth/check", nil)
			if tc.authorization != "" {
				req.Header.Set("Authorization", tc.authorization)
			}
			rec := httptest.NewRecorder()
			serveTestRequest(s, rec, req)
			if rec.Code != tc.status {
				t.Fatalf("status = %d, want %d: %s", rec.Code, tc.status, rec.Body.String())
			}
			if tc.kind != "" {
				response := decodeAPIResponse(t, rec.Body.Bytes())
				data, ok := response.Data.(map[string]string)
				if !ok {
					data = map[string]string{}
					if raw, marshalErr := json.Marshal(response.Data); marshalErr != nil || json.Unmarshal(raw, &data) != nil {
						t.Fatalf("unable to decode response data: %v", response.Data)
					}
				}
				if data["kind"] != tc.kind {
					t.Fatalf("response kind = %v, want %s", data, tc.kind)
				}
			} else if rec.Header().Get("WWW-Authenticate") != "Bearer" {
				t.Fatalf("WWW-Authenticate = %q", rec.Header().Get("WWW-Authenticate"))
			}
			if rec.Header().Get("Cache-Control") != "no-store" {
				t.Fatalf("Cache-Control = %q", rec.Header().Get("Cache-Control"))
			}
		})
	}
}

func TestAuthCheckOwnerToken(t *testing.T) {
	s := newTestServer(t)
	store, err := database.Open(context.Background(), database.Options{Driver: "sqlite", Path: filepath.Join(t.TempDir(), "server.db")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	s.SetDatabase(store)
	secret := "owner-secret"
	hash := sha256.Sum256([]byte(secret))
	issue := database.TokenIssue{ID: "auth-check-owner", OwnerID: "auth-check-account", Kind: "primary", Hash: hex.EncodeToString(hash[:]), Prefix: "own_Check", Encrypted: "cipher"}
	if err := store.CreateOwnerPrimary(context.Background(), issue, "test"); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest(http.MethodGet, "/api/v1/server/auth/check", nil)
	req.Header.Set("Authorization", "Bearer "+secret)
	rec := httptest.NewRecorder()
	serveTestRequest(s, rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d: %s", rec.Code, rec.Body.String())
	}
	response := decodeAPIResponse(t, rec.Body.Bytes())
	data, ok := response.Data.(map[string]string)
	if !ok {
		raw, marshalErr := json.Marshal(response.Data)
		if marshalErr != nil || json.Unmarshal(raw, &data) != nil {
			t.Fatalf("unable to decode response data: %v", response.Data)
		}
	}
	if data["kind"] != "owner" {
		t.Fatalf("response kind = %v, want owner", data)
	}
}
