package server

import (
	"context"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/apimgr/timezones/src/database"
)

func TestOwnerTokensPageShowsOnlyTheAvailableOwnerState(t *testing.T) {
	ctx := context.Background()
	root := clientUpdateTempDir(t)
	store, err := database.Open(ctx, database.Options{Driver: "sqlite", Path: filepath.Join(root, "owner-token-page.db")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	server := newTestServer(t)
	server.SetDatabase(store)
	key := make([]byte, 32)
	security := server.config.Values["server"].(map[string]any)["security"].(map[string]any)
	security["encryption_key"] = base64.StdEncoding.EncodeToString(key)

	request := httptest.NewRequest(http.MethodGet, "/server/preferences/tokens", nil)
	request.Header.Set("Accept", "text/html")
	response := httptest.NewRecorder()
	serveTestRequest(server, response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("anonymous token page status = %d: %s", response.Code, response.Body)
	}
	if body := response.Body.String(); strings.Count(body, "<h1") != 1 || !strings.Contains(body, "new-owner-token") || !strings.Contains(body, "restore-owner-token") || strings.Contains(body, "primary-token-heading") || strings.Contains(body, "create-linked-token-heading") {
		t.Fatalf("anonymous token page rendered an unexpected owner state: %s", body)
	}

	primary, primaryIssue, err := newTokenIssue(key, "owner-page-account", "primary", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.CreateOwnerPrimary(ctx, primaryIssue, "test"); err != nil {
		t.Fatal(err)
	}
	linkedName := "ci"
	linked, linkedIssue, err := newTokenIssue(key, primaryIssue.OwnerID, "linked", &linkedName, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.CreateLinkedToken(ctx, linkedIssue, 25, "test"); err != nil {
		t.Fatal(err)
	}
	request = httptest.NewRequest(http.MethodGet, "/server/preferences/tokens", nil)
	request.Header.Set("Accept", "text/html")
	request.AddCookie(&http.Cookie{Name: ownerTokenCookieName, Value: primary})
	response = httptest.NewRecorder()
	serveTestRequest(server, response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("owner token page status = %d: %s", response.Code, response.Body)
	}
	body := response.Body.String()
	if strings.Count(body, "<h1") != 1 || !strings.Contains(body, "primary-token-heading") || !strings.Contains(body, "linked-tokens-heading") || !strings.Contains(body, "create-linked-token-heading") || !strings.Contains(body, "ci") {
		t.Fatalf("owner token page is missing required sections: %s", body)
	}
	if strings.Contains(body, primary) || strings.Contains(body, linked) {
		t.Fatal("owner token page exposed a token before an explicit reveal")
	}
}

func TestTokenViewCookieIsSignedAndRejectsTampering(t *testing.T) {
	server := newHealthyTestServer(t)
	expires := time.Now().UTC().Add(time.Minute)
	signed, err := server.signTokenViewValue("primary", expires)
	if err != nil {
		t.Fatal(err)
	}
	if got := server.verifyTokenViewValue(signed, time.Now().UTC()); got != "primary" {
		t.Fatalf("valid token-view cookie decoded as %q", got)
	}
	replacement := "0"
	if signed[len(signed)-1] == '0' {
		replacement = "1"
	}
	tampered := signed[:len(signed)-1] + replacement
	if got := server.verifyTokenViewValue(tampered, time.Now().UTC()); got != "" {
		t.Fatalf("tampered token-view cookie decoded as %q", got)
	}
	if got := server.verifyTokenViewValue(signed, expires); got != "" {
		t.Fatalf("expired token-view cookie decoded as %q", got)
	}
}

func TestOwnerTokenWebCreateAndRestoreDelivery(t *testing.T) {
	ctx := context.Background()
	root := clientUpdateTempDir(t)
	store, err := database.Open(ctx, database.Options{Driver: "sqlite", Path: filepath.Join(root, "owner-token-web.db")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	server := newTestServer(t)
	server.SetDatabase(store)
	key := make([]byte, 32)
	security := server.config.Values["server"].(map[string]any)["security"].(map[string]any)
	security["encryption_key"] = base64.StdEncoding.EncodeToString(key)

	csrfCookie, csrfToken := getTokenPageCSRF(t, server)
	create := url.Values{"csrf_token": {csrfToken}}
	created := postTokenPageForm(t, server, "/server/preferences/token/create", create, csrfCookie)
	if created.Code != http.StatusSeeOther {
		t.Fatalf("create primary token status = %d: %s", created.Code, created.Body)
	}
	var ownerCookie, viewCookie *http.Cookie
	for _, cookie := range created.Result().Cookies() {
		switch cookie.Name {
		case ownerTokenCookieName:
			ownerCookie = cookie
		case tokenViewCookieName:
			viewCookie = cookie
		}
	}
	if ownerCookie == nil || !tokenValid(ownerCookie.Value) || viewCookie == nil || server.verifyTokenViewValue(viewCookie.Value, time.Now().UTC()) != "primary" {
		t.Fatalf("created token cookies = %#v", created.Result().Cookies())
	}
	if location := created.Header().Get("Location"); !strings.Contains(location, "notice=created") {
		t.Fatalf("create redirect = %q", location)
	}

	page := httptest.NewRequest(http.MethodGet, "/server/preferences/tokens", nil)
	page.Header.Set("Accept", "text/html")
	page.AddCookie(ownerCookie)
	page.AddCookie(viewCookie)
	pageResponse := httptest.NewRecorder()
	serveTestRequest(server, pageResponse, page)
	if pageResponse.Code != http.StatusOK || !strings.Contains(pageResponse.Body.String(), ownerCookie.Value) {
		t.Fatalf("one-time primary reveal page status = %d: %s", pageResponse.Code, pageResponse.Body)
	}

	restoredRaw, restoredIssue, err := newTokenIssue(key, "owner-restored-account", "primary", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.CreateOwnerPrimary(ctx, restoredIssue, "test"); err != nil {
		t.Fatal(err)
	}
	restoreCSRF, restoreToken := getTokenPageCSRF(t, server)
	restore := url.Values{"csrf_token": {restoreToken}, "token": {restoredRaw}}
	restored := postTokenPageForm(t, server, "/server/preferences/token/restore", restore, restoreCSRF)
	if restored.Code != http.StatusSeeOther {
		t.Fatalf("restore primary token status = %d: %s", restored.Code, restored.Body)
	}
	found := false
	for _, cookie := range restored.Result().Cookies() {
		if cookie.Name == ownerTokenCookieName && cookie.Value == restoredRaw {
			found = true
		}
	}
	if !found {
		t.Fatalf("restore response did not set the primary token cookie: %#v", restored.Result().Cookies())
	}
}

func TestOwnerTokenWebManagementActions(t *testing.T) {
	ctx := context.Background()
	root := clientUpdateTempDir(t)
	store, err := database.Open(ctx, database.Options{Driver: "sqlite", Path: filepath.Join(root, "owner-token-actions.db")})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	server := newTestServer(t)
	server.SetDatabase(store)
	key := make([]byte, 32)
	security := server.config.Values["server"].(map[string]any)["security"].(map[string]any)
	security["encryption_key"] = base64.StdEncoding.EncodeToString(key)
	primary, issue, err := newTokenIssue(key, "owner-web-actions", "primary", nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.CreateOwnerPrimary(ctx, issue, "test"); err != nil {
		t.Fatal(err)
	}
	csrfCookie, csrfToken := getTokenPageCSRF(t, server)

	revealed := postOwnerTokenPageForm(t, server, "/server/preferences/token/reveal", url.Values{"csrf_token": {csrfToken}}, csrfCookie, primary)
	primaryView := tokenPageCookie(t, revealed, tokenViewCookieName)
	if revealed.Code != http.StatusSeeOther || server.verifyTokenViewValue(primaryView.Value, time.Now().UTC()) != "primary" {
		t.Fatalf("reveal primary response = %d: %s", revealed.Code, revealed.Body)
	}
	revealedPage := getOwnerTokenPage(t, server, primary, tokenPageCookie(t, revealed, tokenViewCookieName))
	if !strings.Contains(revealedPage.Body.String(), primary) {
		t.Fatal("explicit primary reveal did not show the token on the redirected page")
	}

	rotated := postOwnerTokenPageForm(t, server, "/server/preferences/token/rotate", url.Values{"csrf_token": {csrfToken}}, csrfCookie, primary)
	if rotated.Code != http.StatusSeeOther {
		t.Fatalf("rotate primary response = %d: %s", rotated.Code, rotated.Body)
	}
	primaryCookie := tokenPageCookie(t, rotated, ownerTokenCookieName)
	if primaryCookie.Value == primary {
		t.Fatal("primary rotation kept the previous token")
	}
	if body := getOwnerTokenPage(t, server, primaryCookie.Value, tokenPageCookie(t, rotated, tokenViewCookieName)).Body.String(); !strings.Contains(body, primaryCookie.Value) {
		t.Fatal("rotated primary token was not shown on the redirected page")
	}

	createLinked := url.Values{"csrf_token": {csrfToken}, "name": {"web-client"}, "expires": {"30d"}}
	created := postOwnerTokenPageForm(t, server, "/server/preferences/tokens", createLinked, csrfCookie, primaryCookie.Value)
	if created.Code != http.StatusSeeOther {
		t.Fatalf("create linked token response = %d: %s", created.Code, created.Body)
	}
	view := tokenPageCookie(t, created, tokenViewCookieName)
	if body := getOwnerTokenPage(t, server, primaryCookie.Value, view).Body.String(); !strings.Contains(body, "web-client") || strings.Count(body, "own_") < 2 {
		t.Fatalf("created linked token is missing from the owner page: %s", body)
	}
	entries, err := store.ListOwnerTokens(ctx, issue.OwnerID)
	if err != nil {
		t.Fatal(err)
	}
	var linkedID string
	for _, entry := range entries {
		if entry.Kind == "linked" {
			linkedID = entry.ID
		}
	}
	if linkedID == "" {
		t.Fatal("created linked token is absent from storage")
	}

	update := url.Values{"csrf_token": {csrfToken}, "name": {"web-renamed"}, "expires": {"90d"}}
	updated := postOwnerTokenPageForm(t, server, "/server/preferences/tokens/"+linkedID+"/update", update, csrfCookie, primaryCookie.Value)
	if updated.Code != http.StatusSeeOther {
		t.Fatalf("update linked token response = %d: %s", updated.Code, updated.Body)
	}
	rotatedLinked := postOwnerTokenPageForm(t, server, "/server/preferences/tokens/"+linkedID+"/rotate", url.Values{"csrf_token": {csrfToken}}, csrfCookie, primaryCookie.Value)
	if rotatedLinked.Code != http.StatusSeeOther {
		t.Fatalf("rotate linked token response = %d: %s", rotatedLinked.Code, rotatedLinked.Body)
	}
	linkedView := tokenPageCookie(t, rotatedLinked, tokenViewCookieName)
	if got := server.verifyTokenViewValue(linkedView.Value, time.Now().UTC()); got != linkedID {
		t.Fatalf("rotated linked token reveal target = %q", got)
	}
	rotatedPage := getOwnerTokenPage(t, server, primaryCookie.Value, linkedView)
	if !strings.Contains(rotatedPage.Body.String(), "web-renamed") || strings.Contains(rotatedPage.Body.String(), "web-client") {
		t.Fatalf("updated linked-token page did not reflect its new name: %s", rotatedPage.Body)
	}

	revokedLinked := postOwnerTokenPageForm(t, server, "/server/preferences/tokens/"+linkedID+"/revoke", url.Values{"csrf_token": {csrfToken}}, csrfCookie, primaryCookie.Value)
	if revokedLinked.Code != http.StatusSeeOther {
		t.Fatalf("revoke linked token response = %d: %s", revokedLinked.Code, revokedLinked.Body)
	}
	csrfCookie = tokenPageCookie(t, revokedLinked, "csrf_token")
	csrfToken = csrfCookie.Value
	revokePrimary := url.Values{"csrf_token": {csrfToken}, "confirm": {primaryCookie.Value[len(primaryCookie.Value)-4:]}}
	revoked := postOwnerTokenPageForm(t, server, "/server/preferences/token/revoke", revokePrimary, csrfCookie, primaryCookie.Value)
	if revoked.Code != http.StatusSeeOther || revoked.Header().Get("Clear-Site-Data") != `"storage"` {
		t.Fatalf("revoke primary response = %d, Clear-Site-Data=%q: %s", revoked.Code, revoked.Header().Get("Clear-Site-Data"), revoked.Body)
	}
	if cookie := tokenPageCookie(t, revoked, ownerTokenCookieName); cookie.MaxAge != -1 {
		t.Fatalf("revoked owner cookie MaxAge = %d", cookie.MaxAge)
	}
	csrfCookie = tokenPageCookie(t, revoked, "csrf_token")
	csrfSecret := mustCSRFSecret(t, server)
	csrfValid := validCSRFToken(csrfCookie.Value, csrfSecret)
	clear(csrfSecret)
	if csrfCookie.Value == csrfToken || !csrfValid {
		t.Fatal("primary token revocation did not issue a fresh signed CSRF cookie")
	}
}

func mustCSRFSecret(t *testing.T, server *Server) []byte {
	t.Helper()
	secret, err := server.csrfSecret()
	if err != nil {
		t.Fatal(err)
	}
	return secret
}

func getTokenPageCSRF(t *testing.T, server *Server) (*http.Cookie, string) {
	t.Helper()
	request := httptest.NewRequest(http.MethodGet, "/server/preferences/tokens", nil)
	request.Header.Set("Accept", "text/html")
	response := httptest.NewRecorder()
	serveTestRequest(server, response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("token page for CSRF setup status = %d: %s", response.Code, response.Body)
	}
	var cookie *http.Cookie
	for _, current := range response.Result().Cookies() {
		if current.Name == "csrf_token" {
			cookie = current
		}
	}
	match := regexp.MustCompile(`name="csrf_token" value="([a-f0-9]{64}\.[a-f0-9]{64})"`).FindStringSubmatch(response.Body.String())
	if cookie == nil || len(match) != 2 || cookie.Value != match[1] {
		t.Fatal("token page did not pair its CSRF cookie and form token")
	}
	return cookie, match[1]
}

func postTokenPageForm(t *testing.T, server *Server, path string, values url.Values, csrfCookie *http.Cookie) *httptest.ResponseRecorder {
	t.Helper()
	request := httptest.NewRequest(http.MethodPost, path, strings.NewReader(values.Encode()))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.AddCookie(csrfCookie)
	response := httptest.NewRecorder()
	serveTestRequest(server, response, request)
	return response
}

func postOwnerTokenPageForm(t *testing.T, server *Server, path string, values url.Values, csrfCookie *http.Cookie, ownerToken string) *httptest.ResponseRecorder {
	t.Helper()
	request := httptest.NewRequest(http.MethodPost, path, strings.NewReader(values.Encode()))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.AddCookie(csrfCookie)
	request.AddCookie(&http.Cookie{Name: ownerTokenCookieName, Value: ownerToken})
	response := httptest.NewRecorder()
	serveTestRequest(server, response, request)
	return response
}

func getOwnerTokenPage(t *testing.T, server *Server, ownerToken string, viewCookie *http.Cookie) *httptest.ResponseRecorder {
	t.Helper()
	request := httptest.NewRequest(http.MethodGet, "/server/preferences/tokens", nil)
	request.Header.Set("Accept", "text/html")
	request.AddCookie(&http.Cookie{Name: ownerTokenCookieName, Value: ownerToken})
	request.AddCookie(viewCookie)
	response := httptest.NewRecorder()
	serveTestRequest(server, response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("owner token page status = %d: %s", response.Code, response.Body)
	}
	return response
}

func tokenPageCookie(t *testing.T, response *httptest.ResponseRecorder, name string) *http.Cookie {
	t.Helper()
	var found *http.Cookie
	for _, cookie := range response.Result().Cookies() {
		if cookie.Name == name {
			found = cookie
		}
	}
	if found != nil {
		return found
	}
	t.Fatalf("response has no %q cookie: %#v", name, response.Result().Cookies())
	return nil
}
