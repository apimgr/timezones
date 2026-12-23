package server

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
)

func TestPreferenceSyncExportContentNegotiation(t *testing.T) {
	t.Setenv("DOMAIN", "timezones.example")
	s := newTestServer(t)
	request := httptest.NewRequest(http.MethodGet, "/server/preferences/sync", nil)
	request.Host = "timezones.example"
	request.AddCookie(acceptedPreferenceConsentCookie())
	request.AddCookie(&http.Cookie{Name: "theme", Value: "light"})
	request.AddCookie(&http.Cookie{Name: "lang", Value: "fr"})
	request.AddCookie(&http.Cookie{Name: "cookie_consent", Value: "must-not-export"})
	response := httptest.NewRecorder()
	serveTestRequest(s, response, request)
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), "/server/preferences/sync/import?lang=fr&amp;theme=light") {
		t.Fatalf("HTML export response = %d, %s", response.Code, response.Body.String())
	}

	request = httptest.NewRequest(http.MethodGet, "/server/preferences/sync", nil)
	request.Header.Set("Accept", "text/plain")
	request.Host = "timezones.example"
	request.AddCookie(&http.Cookie{Name: "theme", Value: "light"})
	response = httptest.NewRecorder()
	serveTestRequest(s, response, request)
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), "URL: http://timezones.example:8080/server/preferences/sync/import?") || !strings.Contains(response.Body.String(), "Code: ") {
		t.Fatalf("plain export response = %d, %s", response.Code, response.Body.String())
	}
}

func TestPreferenceSyncImportMergesAndValidatesValues(t *testing.T) {
	s := newTestServer(t)
	code := base64.RawURLEncoding.EncodeToString([]byte("theme=light&lang=fr&cookie_consent=bad"))
	request := httptest.NewRequest(http.MethodGet, "/api/v1/server/preferences/sync/import?code="+url.QueryEscape(code)+"&theme=dark&unknown=unsafe", nil)
	request.AddCookie(acceptedPreferenceConsentCookie())
	response := httptest.NewRecorder()
	serveTestRequest(s, response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("import status = %d, body=%s", response.Code, response.Body.String())
	}
	var body struct {
		OK   bool `json:"ok"`
		Data struct {
			Theme   string   `json:"theme"`
			Lang    string   `json:"lang"`
			Applied []string `json:"applied"`
			Ignored []string `json:"ignored"`
		} `json:"data"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if !body.OK || body.Data.Theme != "dark" || body.Data.Lang != "fr" {
		t.Fatalf("import result = %+v", body)
	}
	if !containsString(body.Data.Applied, "theme") || !containsString(body.Data.Applied, "lang") {
		t.Fatalf("applied = %#v", body.Data.Applied)
	}
	if !containsString(body.Data.Ignored, "cookie_consent") || !containsString(body.Data.Ignored, "unknown") {
		t.Fatalf("ignored = %#v", body.Data.Ignored)
	}
	setCookies := strings.Join(response.Header().Values("Set-Cookie"), "\n")
	if !strings.Contains(setCookies, "theme=dark") || !strings.Contains(setCookies, "lang=fr") || strings.Contains(setCookies, "cookie_consent=bad") {
		t.Fatalf("import cookies = %q", setCookies)
	}
}

func TestPreferenceSyncDoesNotApplyWithoutConsent(t *testing.T) {
	s := newTestServer(t)
	request := httptest.NewRequest(http.MethodGet, "/api/v1/server/preferences/sync/import?theme=light&lang=fr", nil)
	response := httptest.NewRecorder()
	serveTestRequest(s, response, request)
	if response.Code != http.StatusOK || response.Header().Get("Set-Cookie") != "" {
		t.Fatalf("blocked import response = %d, cookies=%q", response.Code, response.Header().Get("Set-Cookie"))
	}
	var body struct {
		Data struct {
			Theme           string `json:"theme"`
			Lang            string `json:"lang"`
			ConsentRequired bool   `json:"consent_required"`
		} `json:"data"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Data.Theme != "dark" || body.Data.Lang != "fr" || !body.Data.ConsentRequired {
		t.Fatalf("blocked state = %+v", body.Data)
	}
}

func TestDecodePreferenceCodeAcceptsURLsQueriesAndBase64(t *testing.T) {
	canonical := "lang=fr&theme=dark"
	encoded := base64.RawURLEncoding.EncodeToString([]byte(canonical))
	padded := base64.URLEncoding.EncodeToString([]byte(canonical))
	for _, test := range []struct {
		name string
		code string
	}{
		{name: "query", code: canonical},
		{name: "full URL", code: "https://example.test/server/preferences/sync/import?" + canonical},
		{name: "unpadded base64url", code: encoded},
		{name: "padded base64url", code: padded},
	} {
		t.Run(test.name, func(t *testing.T) {
			values := decodePreferenceCode(test.code)
			if values.Get("lang") != "fr" || values.Get("theme") != "dark" {
				t.Fatalf("decoded values = %#v", values)
			}
		})
	}
	if values := decodePreferenceCode(strings.Repeat("x", 2049)); len(values) != 0 {
		t.Fatalf("oversized code was not discarded: %#v", values)
	}
}

func TestPreferenceSyncDirectValuesOverrideCode(t *testing.T) {
	merged := mergePreferenceInput(url.Values{"theme": {"dark"}}, decodePreferenceCode("theme=light&lang=fr"))
	if merged.Get("theme") != "dark" || merged.Get("lang") != "fr" {
		t.Fatalf("merged preference values = %#v", merged)
	}
}

func TestPreferenceRedirectRejectsExternalAndRecursiveTargets(t *testing.T) {
	for _, target := range []string{"//evil.example", "/\\evil.example", "https://evil.example", "/server/preferences/sync/import", "/server/preferences"} {
		t.Run(target, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodPost, "/server/preferences/sync?redirect="+url.QueryEscape(target), nil)
			request.Host = "timezones.example"
			if got := preferenceRedirectTarget(request, "/server/preferences/sync"); got != "/server/preferences/sync" {
				t.Fatalf("redirect target = %q", got)
			}
		})
	}
	request := httptest.NewRequest(http.MethodPost, "/", nil)
	request.Host = "timezones.example"
	request.Header.Set("Referer", "http://timezones.example/timezones?lang=fr")
	if got := preferenceRedirectTarget(request, "/server/preferences/sync"); got != "/timezones?lang=fr" {
		t.Fatalf("same-origin referer target = %q", got)
	}
}

func TestPreferenceSaveAPIRequiresAtLeastOneValidValue(t *testing.T) {
	s := newTestServer(t)
	request := httptest.NewRequest(http.MethodPost, "/api/v1/server/preferences", strings.NewReader(`{"theme":"invalid"}`))
	request.Header.Set("Content-Type", "application/json")
	response := httptest.NewRecorder()
	serveTestRequest(s, response, request)
	if response.Code != http.StatusBadRequest {
		t.Fatalf("save status = %d, body=%s", response.Code, response.Body.String())
	}
	var body APIErrorResponse
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Error != "VALIDATION_FAILED" {
		t.Fatalf("error code = %q", body.Error)
	}
}
