package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/apimgr/timezones/src/common/i18n"
)

func acceptedPreferenceConsentCookie() *http.Cookie {
	value := `{"essential":true,"preferences":true,"analytics":false,"timestamp":1}`
	return &http.Cookie{Name: "cookie_consent", Value: url.PathEscape(value)}
}

func TestMatchAcceptLanguage(t *testing.T) {
	tests := []struct {
		name   string
		header string
		want   string
	}{
		{name: "regional French", header: "fr-CA,fr;q=0.9,en;q=0.8", want: "fr"},
		{name: "unsupported then supported", header: "ja,en-US;q=0.8", want: "en"},
		{name: "Arabic", header: "ar-EG", want: "ar"},
		{name: "malformed", header: "%%%", want: ""},
		{name: "empty", header: "", want: ""},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := matchAcceptLanguage(test.header); got != test.want {
				t.Fatalf("matchAcceptLanguage(%q) = %q, want %q", test.header, got, test.want)
			}
		})
	}
}

func TestLanguageMiddlewarePriorityAndCookie(t *testing.T) {
	var got string
	next := languageMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = requestLanguage(r)
		w.WriteHeader(http.StatusNoContent)
	}))

	request := httptest.NewRequest(http.MethodGet, "/?lang=es", nil)
	request.Header.Set("Accept-Language", "fr")
	request.AddCookie(acceptedPreferenceConsentCookie())
	response := httptest.NewRecorder()
	next.ServeHTTP(response, request)
	if got != "es" {
		t.Fatalf("query language = %q, want es", got)
	}
	if response.Header().Get("Content-Language") != "es" {
		t.Fatalf("Content-Language = %q, want es", response.Header().Get("Content-Language"))
	}
	var cookie *http.Cookie
	for _, candidate := range response.Result().Cookies() {
		if candidate.Name == "lang" {
			cookie = candidate
		}
	}
	if cookie == nil || cookie.Value != "es" || cookie.MaxAge <= 0 || cookie.HttpOnly {
		t.Fatalf("language cookie was not persisted securely: %#v", cookie)
	}

	request = httptest.NewRequest(http.MethodGet, "/", nil)
	request.AddCookie(&http.Cookie{Name: "lang", Value: "de"})
	request.AddCookie(acceptedPreferenceConsentCookie())
	request.Header.Set("Accept-Language", "fr")
	next.ServeHTTP(httptest.NewRecorder(), request)
	if got != "de" {
		t.Fatalf("cookie language = %q, want de", got)
	}

	request = httptest.NewRequest(http.MethodGet, "/", nil)
	request.Header.Set("Accept-Language", "it-IT,it;q=0.9")
	next.ServeHTTP(httptest.NewRecorder(), request)
	if got != "it" {
		t.Fatalf("Accept-Language = %q, want it", got)
	}
}

func TestUnsupportedLanguageQueryUsesEnglishWithoutWritingCookie(t *testing.T) {
	var got string
	next := languageMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = requestLanguage(r)
		w.WriteHeader(http.StatusNoContent)
	}))
	request := httptest.NewRequest(http.MethodGet, "/?lang=xx", nil)
	request.Header.Set("Accept-Language", "fr")
	request.AddCookie(&http.Cookie{Name: "lang", Value: "de"})
	request.AddCookie(acceptedPreferenceConsentCookie())
	response := httptest.NewRecorder()
	next.ServeHTTP(response, request)
	if got != "en" || response.Header().Get("Content-Language") != "en" {
		t.Fatalf("unsupported query language = %q, Content-Language = %q; want en", got, response.Header().Get("Content-Language"))
	}
	for _, cookie := range response.Result().Cookies() {
		if cookie.Name == "lang" {
			t.Fatal("unsupported query language wrote a preference cookie")
		}
	}
}

func TestConfiguredLanguageFallbackAndAvailability(t *testing.T) {
	var got string
	next := languageMiddlewareWithSettings(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = requestLanguage(r)
		w.WriteHeader(http.StatusNoContent)
	}), "de", []string{"en", "de"})

	request := httptest.NewRequest(http.MethodGet, "/", nil)
	request.Header.Set("Accept-Language", "fr")
	next.ServeHTTP(httptest.NewRecorder(), request)
	if got != "de" {
		t.Fatalf("unsupported Accept-Language fallback = %q, want configured default de", got)
	}

	request = httptest.NewRequest(http.MethodGet, "/?lang=fr", nil)
	request.AddCookie(acceptedPreferenceConsentCookie())
	response := httptest.NewRecorder()
	next.ServeHTTP(response, request)
	if got != "en" {
		t.Fatalf("disabled query language = %q, want en", got)
	}
	for _, cookie := range response.Result().Cookies() {
		if cookie.Name == "lang" {
			t.Fatal("disabled query language wrote a preference cookie")
		}
	}
}

func TestAPIErrorUsesLocalizedMessageKey(t *testing.T) {
	response := httptest.NewRecorder()
	response.Header().Set("Content-Language", "es")
	respondError(response, http.StatusBadRequest, "Invalid pagination parameters")

	var body APIErrorResponse
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode API error: %v", err)
	}
	if body.Message != i18n.Translate("es", "errors.api_bad_request") {
		t.Fatalf("API error message = %q, want localized catalog message %q", body.Message, i18n.Translate("es", "errors.api_bad_request"))
	}
	if body.Error != "BAD_REQUEST" {
		t.Fatalf("API error code = %q, want BAD_REQUEST", body.Error)
	}
}

func TestHandleLocaleServesOnlyRegisteredCatalogs(t *testing.T) {
	server := &Server{}
	for _, test := range []struct {
		path    string
		status  int
		content string
	}{
		{path: "/locales/en.json", status: http.StatusOK, content: `"language": "en"`},
		{path: "/locales/ar.json", status: http.StatusOK, content: `"direction": "rtl"`},
		{path: "/locales/unknown.json", status: http.StatusNotFound},
		{path: "/locales/en/../es.json", status: http.StatusNotFound},
	} {
		request := httptest.NewRequest(http.MethodGet, test.path, nil)
		response := httptest.NewRecorder()
		server.handleLocale(response, request)
		if response.Code != test.status {
			t.Errorf("%s status = %d, want %d", test.path, response.Code, test.status)
		}
		if test.content != "" && !strings.Contains(response.Body.String(), test.content) {
			t.Errorf("%s response missing %q", test.path, test.content)
		}
	}
}
