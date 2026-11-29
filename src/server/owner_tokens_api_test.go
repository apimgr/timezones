package server

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/apimgr/timezones/src/database"
)

func TestOwnerTokenAPILifecycle(t *testing.T) {
	ctx := context.Background()
	root := clientUpdateTempDir(t)
	store, err := database.Open(ctx, database.Options{Driver: "sqlite", Path: filepath.Join(root, "owner-tokens.db")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	server := newTestServer(t)
	server.SetDatabase(store)
	security := server.config.Values["server"].(map[string]any)["security"].(map[string]any)
	security["encryption_key"] = base64.StdEncoding.EncodeToString(make([]byte, 32))

	issue := requestOwnerTokenAPI(t, server, http.MethodPost, "/api/v1/server/preferences/tokens/primary", "", "")
	if issue.Code != http.StatusCreated {
		t.Fatalf("issue primary status = %d: %s", issue.Code, issue.Body)
	}
	primary := tokenAPIData(t, issue, "owner_token")
	if !strings.HasPrefix(primary, "own_") || len(primary) != 36 {
		t.Fatalf("issued primary token format = %q", primary)
	}

	listed := requestOwnerTokenAPI(t, server, http.MethodGet, "/api/v1/server/preferences/tokens", primary, "")
	if listed.Code != http.StatusOK {
		t.Fatalf("list tokens status = %d: %s", listed.Code, listed.Body)
	}
	listData := tokenAPIObject(t, listed)
	if _, ok := listData["primary"].(map[string]any); !ok {
		t.Fatalf("primary summary = %#v", listData["primary"])
	}
	if linked, ok := listData["linked"].([]any); !ok || len(linked) != 0 {
		t.Fatalf("initial linked tokens = %#v", listData["linked"])
	}

	created := requestOwnerTokenAPI(t, server, http.MethodPost, "/api/v1/server/preferences/tokens", primary, `{"name":"ci","expires":"30d"}`)
	if created.Code != http.StatusCreated {
		t.Fatalf("create linked token status = %d: %s", created.Code, created.Body)
	}
	linkedToken := tokenAPIData(t, created, "linked_token")
	linkedData := tokenAPIObject(t, created)
	linkedID, ok := linkedData["id"].(string)
	if !ok || linkedID == "" {
		t.Fatalf("created linked token id = %#v", linkedData["id"])
	}
	if _, exists := linkedData["token"]; exists {
		t.Fatalf("created token exposes an undocumented raw token field: %#v", linkedData)
	}

	updated := requestOwnerTokenAPI(t, server, http.MethodPatch, "/api/v1/server/preferences/tokens/"+linkedID, primary, `{"name":"build","expires":"90d"}`)
	if updated.Code != http.StatusOK {
		t.Fatalf("update linked token status = %d: %s", updated.Code, updated.Body)
	}
	if name := tokenAPIObject(t, updated)["name"]; name != "build" {
		t.Fatalf("updated linked token name = %#v", name)
	}

	revealed := requestOwnerTokenAPI(t, server, http.MethodPost, "/api/v1/server/preferences/tokens/"+linkedID+"/reveal", primary, "")
	if revealed.Code != http.StatusOK || tokenAPIData(t, revealed, "linked_token") != linkedToken {
		t.Fatalf("reveal linked token response = %d: %s", revealed.Code, revealed.Body)
	}

	rotated := requestOwnerTokenAPI(t, server, http.MethodPost, "/api/v1/server/preferences/tokens/"+linkedID+"/rotate", primary, "")
	if rotated.Code != http.StatusOK || tokenAPIData(t, rotated, "linked_token") == linkedToken {
		t.Fatalf("rotate linked token response = %d: %s", rotated.Code, rotated.Body)
	}
	revokedLinked := requestOwnerTokenAPI(t, server, http.MethodDelete, "/api/v1/server/preferences/tokens/"+linkedID, primary, "")
	if revokedLinked.Code != http.StatusOK || tokenAPIObject(t, revokedLinked)["status"] != "revoked" {
		t.Fatalf("revoke linked token response = %d: %s", revokedLinked.Code, revokedLinked.Body)
	}

	revealedPrimary := requestOwnerTokenAPI(t, server, http.MethodPost, "/api/v1/server/preferences/tokens/primary/reveal", primary, "")
	if revealedPrimary.Code != http.StatusOK || tokenAPIData(t, revealedPrimary, "owner_token") != primary {
		t.Fatalf("reveal primary token response = %d: %s", revealedPrimary.Code, revealedPrimary.Body)
	}
	rotatedPrimary := requestOwnerTokenAPI(t, server, http.MethodPost, "/api/v1/server/preferences/tokens/primary/rotate", primary, "")
	if rotatedPrimary.Code != http.StatusOK {
		t.Fatalf("rotate primary token status = %d: %s", rotatedPrimary.Code, rotatedPrimary.Body)
	}
	newPrimary := tokenAPIData(t, rotatedPrimary, "owner_token")
	if newPrimary == primary {
		t.Fatal("primary token rotation did not change the token")
	}
	if oldCredential := requestOwnerTokenAPI(t, server, http.MethodGet, "/api/v1/server/preferences/tokens", primary, ""); oldCredential.Code != http.StatusUnauthorized {
		t.Fatalf("old primary token status after rotation = %d: %s", oldCredential.Code, oldCredential.Body)
	}

	revokedPrimary := requestOwnerTokenAPI(t, server, http.MethodDelete, "/api/v1/server/preferences/tokens/primary", newPrimary, fmt.Sprintf(`{"confirm":%q}`, newPrimary[len(newPrimary)-4:]))
	if revokedPrimary.Code != http.StatusOK {
		t.Fatalf("revoke primary token status = %d: %s", revokedPrimary.Code, revokedPrimary.Body)
	}
	if afterRevoke := requestOwnerTokenAPI(t, server, http.MethodGet, "/api/v1/server/preferences/tokens", newPrimary, ""); afterRevoke.Code != http.StatusUnauthorized {
		t.Fatalf("primary token status after revocation = %d: %s", afterRevoke.Code, afterRevoke.Body)
	}
}

func TestOwnerTokenAPIAuthorizationAndValidation(t *testing.T) {
	ctx := context.Background()
	root := clientUpdateTempDir(t)
	store, err := database.Open(ctx, database.Options{Driver: "sqlite", Path: filepath.Join(root, "owner-token-errors.db")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	server := newTestServer(t)
	server.SetDatabase(store)
	security := server.config.Values["server"].(map[string]any)["security"].(map[string]any)
	security["encryption_key"] = base64.StdEncoding.EncodeToString(make([]byte, 32))

	if response := requestOwnerTokenAPI(t, server, http.MethodGet, "/api/v1/server/preferences/tokens", "", ""); response.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated token list status = %d: %s", response.Code, response.Body)
	}
	issue := requestOwnerTokenAPI(t, server, http.MethodPost, "/api/v1/server/preferences/tokens/primary", "", "")
	primary := tokenAPIData(t, issue, "owner_token")
	if response := requestOwnerTokenAPI(t, server, http.MethodPost, "/api/v1/server/preferences/tokens/primary", primary, ""); response.Code != http.StatusConflict {
		t.Fatalf("primary issuance with a valid token status = %d: %s", response.Code, response.Body)
	}
	if response := requestOwnerTokenAPI(t, server, http.MethodPost, "/api/v1/server/preferences/tokens", primary, `{"name":"ci","expires":"never","unexpected":true}`); response.Code != http.StatusBadRequest {
		t.Fatalf("unknown linked-token field status = %d: %s", response.Code, response.Body)
	}
	created := requestOwnerTokenAPI(t, server, http.MethodPost, "/api/v1/server/preferences/tokens", primary, `{"name":"ci","expires":"never"}`)
	if created.Code != http.StatusCreated {
		t.Fatalf("create linked token status = %d: %s", created.Code, created.Body)
	}
	linkedToken := tokenAPIData(t, created, "linked_token")
	linkedID, _ := tokenAPIObject(t, created)["id"].(string)
	if response := requestOwnerTokenAPI(t, server, http.MethodGet, "/api/v1/server/preferences/tokens", linkedToken, ""); response.Code != http.StatusForbidden {
		t.Fatalf("linked token management status = %d: %s", response.Code, response.Body)
	}
	if response := requestOwnerTokenAPI(t, server, http.MethodPatch, "/api/v1/server/preferences/tokens/"+linkedID, primary, `{"expires":"7d","expires_on":"2027-01-01"}`); response.Code != http.StatusBadRequest {
		t.Fatalf("conflicting expiry update status = %d: %s", response.Code, response.Body)
	}
	if response := requestOwnerTokenAPI(t, server, http.MethodDelete, "/api/v1/server/preferences/tokens/primary", primary, `{"confirm":"nope"}`); response.Code != http.StatusBadRequest {
		t.Fatalf("invalid primary revoke confirmation status = %d: %s", response.Code, response.Body)
	}
}

func requestOwnerTokenAPI(t *testing.T, server *Server, method, path, bearer, body string) *httptest.ResponseRecorder {
	t.Helper()
	request := httptest.NewRequest(method, path, strings.NewReader(body))
	request.Header.Set("Accept", "application/json")
	if body != "" {
		request.Header.Set("Content-Type", "application/json")
	}
	if bearer != "" {
		request.Header.Set("Authorization", "Bearer "+bearer)
	}
	request.RemoteAddr = "192.0.2.77:1234"
	response := httptest.NewRecorder()
	serveTestRequest(server, response, request)
	return response
}

func tokenAPIObject(t *testing.T, response *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var envelope struct {
		OK   bool           `json:"ok"`
		Data map[string]any `json:"data"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &envelope); err != nil {
		t.Fatalf("decode token API response: %v (%s)", err, response.Body)
	}
	if !envelope.OK || envelope.Data == nil {
		t.Fatalf("token API response envelope = %#v", envelope)
	}
	return envelope.Data
}

func tokenAPIData(t *testing.T, response *httptest.ResponseRecorder, field string) string {
	t.Helper()
	value, ok := tokenAPIObject(t, response)[field].(string)
	if !ok || value == "" {
		t.Fatalf("token API response field %q = %#v", field, tokenAPIObject(t, response)[field])
	}
	return value
}
