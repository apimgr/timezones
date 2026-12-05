package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func resetContactAntispamForTest() {
	contactAntispam.Lock()
	contactAntispam.rates = nil
	contactAntispam.strikes = nil
	contactAntispam.bans = nil
	contactAntispam.duplicates = nil
	contactAntispam.order = nil
	contactAntispam.blocked = nil
	contactAntispam.Unlock()
}

func setContactConfigValue(s *Server, path []string, value any) {
	current := s.config.Values
	for _, key := range path[:len(path)-1] {
		next, ok := current[key].(map[string]any)
		if !ok {
			next = make(map[string]any)
			current[key] = next
		}
		current = next
	}
	current[path[len(path)-1]] = value
}

func TestContactRateLimitCheckOnlyAndCount(t *testing.T) {
	resetContactAntispamForTest()
	s := newTestServer(t)
	setContactConfigValue(s, []string{"server", "pages", "contact", "antispam", "global"}, 1)
	setContactConfigValue(s, []string{"server", "pages", "contact", "antispam", "per_email"}, 0)
	setContactConfigValue(s, []string{"server", "pages", "contact", "antispam", "per_ip"}, 0)
	r := httptest.NewRequest("POST", "/server/contact", nil)
	r.RemoteAddr = "192.0.2.10:1234"
	if reason, _ := s.checkContactRateLimit(r, "person@example.test", false); reason != "" {
		t.Fatalf("initial check returned %q", reason)
	}
	if reason, _ := s.checkContactRateLimit(r, "person@example.test", true); reason != "" {
		t.Fatalf("first counted submission returned %q", reason)
	}
	if reason, remaining := s.checkContactRateLimit(r, "person@example.test", false); reason != "rate_global" || remaining <= 0 {
		t.Fatalf("limit result = (%q, %s), want rate_global and positive retry", reason, remaining)
	}
}

func TestContactStrikesBanAndAnonymizingNetworkExemption(t *testing.T) {
	resetContactAntispamForTest()
	s := newTestServer(t)
	setContactConfigValue(s, []string{"server", "pages", "contact", "antispam", "strikes"}, 2)
	setContactConfigValue(s, []string{"server", "pages", "contact", "antispam", "ban_hours"}, 1)
	r := httptest.NewRequest("POST", "/server/contact", nil)
	r.RemoteAddr = "192.0.2.11:1234"
	s.recordContactStrike(r)
	s.recordContactStrike(r)
	if remaining := s.contactBanRemaining(r); remaining <= 0 {
		t.Fatal("strike threshold did not create a temporary ban")
	}
	setContactConfigValue(s, []string{"server", "tor", "onion_address"}, "privacyexample.onion")
	onion := httptest.NewRequest("POST", "/server/contact", nil)
	onion.Host = "privacyexample.onion"
	onion.RemoteAddr = "192.0.2.11:1234"
	s.recordContactStrike(onion)
	if s.contactUsesAnonymizingNetwork(onion) != true || s.contactBanRemaining(onion) != 0 {
		t.Fatal("onion request was not exempt from IP strikes and bans")
	}
}

func TestContactOriginValidation(t *testing.T) {
	s := newTestServer(t)
	r := httptest.NewRequest("POST", "http://example.test/server/contact", nil)
	r.Host = "example.test"
	r.Header.Set("Sec-Fetch-Site", "same-origin")
	if !contactOriginValid(s, r) {
		t.Fatal("same-origin fetch metadata alone should pass")
	}
	r.Header.Set("Sec-Fetch-Site", "cross-site")
	if contactOriginValid(s, r) {
		t.Fatal("cross-site fetch metadata should fail")
	}
	r.Header.Del("Sec-Fetch-Site")
	if contactOriginValid(s, r) {
		t.Fatal("request without origin, referer, or fetch metadata should fail")
	}
	r.Header.Set("Origin", "https://elsewhere.test")
	if contactOriginValid(s, r) {
		t.Fatal("mismatched origin should fail")
	}
}

func TestContactCaptchaProviderFallbackAndOnionSelection(t *testing.T) {
	s := newTestServer(t)
	setContactConfigValue(s, []string{"server", "pages", "contact", "captcha"}, "hcaptcha")
	if provider := s.contactCaptchaProvider(httptest.NewRequest("GET", "http://example.test", nil)); provider != "simple" {
		t.Fatalf("missing provider keys selected %q, want simple", provider)
	}
	setContactConfigValue(s, []string{"server", "pages", "contact", "captcha_site_key"}, "public-site-key")
	setContactConfigValue(s, []string{"server", "pages", "contact", "captcha_secret_key"}, "private-secret")
	clearnet := httptest.NewRequest("GET", "https://example.test/server/contact", nil)
	descriptor := s.contactCaptchaDescriptor(clearnet, "captcha-id", "2 + 3")
	if descriptor["provider"] != "hcaptcha" || descriptor["site_key"] != "public-site-key" {
		t.Fatalf("provider descriptor = %#v", descriptor)
	}
	fallback, ok := descriptor["fallback"].(map[string]string)
	if !ok || fallback["captcha_id"] != "captcha-id" || fallback["question"] != "2 + 3" {
		t.Fatalf("provider fallback descriptor = %#v", descriptor["fallback"])
	}
	setContactConfigValue(s, []string{"server", "tor", "onion_address"}, "privacyexample.onion")
	r := httptest.NewRequest("GET", "http://privacyexample.onion/server/contact", nil)
	r.Host = "privacyexample.onion"
	if provider := s.contactCaptchaProvider(r); provider != "simple" {
		t.Fatalf("onion request selected %q, want simple", provider)
	}
	if origins := s.contactCaptchaCSPOrigins(r); len(origins) != 0 {
		t.Fatalf("onion request returned provider CSP origins: %v", origins)
	}
}

func TestCaptchaCSPOriginsAreScopedToProtectedForms(t *testing.T) {
	s := newTestServer(t)
	setContactConfigValue(s, []string{"server", "pages", "contact", "captcha"}, "recaptcha")
	setContactConfigValue(s, []string{"server", "pages", "contact", "captcha_site_key"}, "public-site-key")
	setContactConfigValue(s, []string{"server", "pages", "contact", "captcha_secret_key"}, "private-secret")
	handler := s.securityHeadersMiddleware(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	for _, test := range []struct {
		path      string
		wantHosts bool
	}{
		{path: "/server/contact", wantHosts: true},
		{path: "/server/security", wantHosts: true},
		{path: "/server/about"},
		{path: "/api/v1/server/contact"},
	} {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, test.path, nil))
		policy := response.Header().Get("Content-Security-Policy")
		containsProvider := strings.Contains(policy, "https://www.google.com")
		if containsProvider != test.wantHosts {
			t.Errorf("CSP for %s contains CAPTCHA provider=%t, want %t: %s", test.path, containsProvider, test.wantHosts, policy)
		}
	}
}

func TestContactContentChecksMarkupLinksAndEmailDomain(t *testing.T) {
	if !contactMarkup("hello &#x3c;script&#x3e;") || !contactMarkup("[url]bad[/url]") {
		t.Fatal("encoded HTML or BBCode markup was not detected")
	}
	s := newTestServer(t)
	r := httptest.NewRequest("POST", "http://example.test/server/contact", nil)
	r.Host = "example.test"
	submission := securitySubmission{Type: "privacy", Name: "Sender", Email: "person@example.test", Subject: "Privacy", Message: "Please contact me at person@external.test"}
	if reason, ok := s.contactContentAllowed(submission, r); !ok {
		t.Fatalf("email domain was treated as a link: %s", reason)
	}
	submission.Message = "Please visit https://external.test/path"
	if reason, ok := s.contactContentAllowed(submission, r); ok || reason != "content" {
		t.Fatalf("external link result = (%q, %t), want content rejection", reason, ok)
	}
	submission.Message = "<b>plain text</b>"
	if reason, ok := s.contactContentAllowed(submission, r); ok || reason != "markup" {
		t.Fatalf("markup result = (%q, %t), want markup rejection", reason, ok)
	}
}

func TestContactDuplicateCacheNormalizesAndExpires(t *testing.T) {
	resetContactAntispamForTest()
	s := newTestServer(t)
	setContactConfigValue(s, []string{"server", "pages", "contact", "antispam", "duplicate_window_hours"}, 1)
	now := time.Unix(1_800_000_000, 0)
	one := securitySubmission{Email: "Person@Example.test", Subject: "Hello   there", Message: "A\nmessage"}
	if s.contactDuplicateSeen(one, now) {
		t.Fatal("first submission was marked duplicate")
	}
	two := securitySubmission{Email: " person@example.test ", Subject: "hello there", Message: "a message"}
	if !s.contactDuplicateSeen(two, now.Add(time.Minute)) {
		t.Fatal("normalized repeat was not marked duplicate")
	}
	if s.contactDuplicateSeen(two, now.Add(2*time.Hour)) {
		t.Fatal("expired duplicate was still blocked")
	}
}
