package server

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/apimgr/timezones/src/config"
)

func TestContactFailureDetails(t *testing.T) {
	tests := []struct {
		field, message, reason string
		strike                 bool
	}{
		{"origin", "", "origin", true},
		{"honeypot", "", "honeypot", true},
		{"captcha", "", "captcha", true},
		{"form_token_replay", "", "replay", true},
		{"review_token_replay", "", "replay", true},
		{"form_token", "", "fill_time", false},
		{"review_token", "", "review", true},
		{"message_markup", "", "markup", true},
		{"unknown", "markup", "markup", true},
		{"message", "", "content", true},
		{"reported_url", "", "content", true},
		{"duplicate", "", "duplicate", true},
		{"rate_ip", "", "rate_ip", false},
		{"rate_email", "", "rate_email", false},
		{"rate_global", "", "rate_global", false},
		{"banned", "", "banned", false},
		{"shape", "", "shape", false},
		{"other", "", "shape", false},
	}
	for _, test := range tests {
		t.Run(test.field+"/"+test.message, func(t *testing.T) {
			reason, strike := contactFailureDetails(test.field, test.message)
			if reason != test.reason || strike != test.strike {
				t.Fatalf("contactFailureDetails(%q, %q) = %q, %t; want %q, %t", test.field, test.message, reason, strike, test.reason, test.strike)
			}
		})
	}
}

func TestContactTextAndOriginValidation(t *testing.T) {
	for _, test := range []struct {
		value string
		want  bool
	}{
		{"plain timezone note", false},
		{"<script>alert(1)</script>", true},
		{"&lt;script&gt;", true},
		{"[url=https://example.test]", true},
		{"[img]x[/img]", true},
	} {
		if got := contactMarkup(test.value); got != test.want {
			t.Errorf("contactMarkup(%q) = %t, want %t", test.value, got, test.want)
		}
	}

	s := newTestServer(t)
	t.Setenv("DOMAIN", "127.0.0.1")
	req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8080/server/contact", nil)
	req.Header.Set("Origin", "http://127.0.0.1:8080")
	if !contactOriginValid(s, req) {
		t.Fatal("same-origin request was rejected")
	}
	req.Header.Set("Origin", "https://attacker.example")
	if contactOriginValid(s, req) {
		t.Fatal("cross-origin request was accepted")
	}
	req.Header.Set("Origin", "")
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	if contactOriginValid(s, req) {
		t.Fatal("cross-site fetch metadata was accepted")
	}
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	if !contactOriginValid(s, req) {
		t.Fatal("same-origin fetch metadata without Origin was rejected")
	}
}

func TestContactLinkAndContentRules(t *testing.T) {
	t.Setenv("DOMAIN", "127.0.0.1")
	s := newTestServer(t)
	req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8080/server/contact", nil)
	if !s.contactLinksAllowed("See https://127.0.0.1:8080/timezones", req) {
		t.Fatal("link to a timezone page on this server was rejected")
	}
	if s.contactLinksAllowed("See https://attacker.example/path", req) {
		t.Fatal("unconfigured external link was accepted")
	}
	if got := findContactLinks("mail timezone@example.org or https://example.test/path"); len(got) != 1 || !strings.Contains(got[0], "example.test") {
		t.Fatalf("findContactLinks() = %v, want only the URL", got)
	}

	security := securitySubmission{Type: "security", Message: "<markup is accepted in a security report>"}
	if reason, ok := s.contactContentAllowed(security, req); !ok || reason != "" {
		t.Fatalf("security report content rule = %q, %t; want allowed", reason, ok)
	}
	general := securitySubmission{Name: "<b>visitor</b>", Email: "user@example.org", Message: "Timezone issue"}
	if reason, ok := s.contactContentAllowed(general, req); ok || reason != "markup" {
		t.Fatalf("markup content rule = %q, %t; want markup rejection", reason, ok)
	}
	general.Name = "Visitor"
	general.Subject = "Question"
	if reason, ok := s.contactContentAllowed(general, req); !ok || reason != "" {
		t.Fatalf("plain contact content rule = %q, %t; want allowed", reason, ok)
	}
}

func TestConfiguredContactValues(t *testing.T) {
	for _, test := range []struct {
		value any
		want  []string
	}{
		{[]string{" one ", "two"}, []string{" one ", "two"}},
		{[]any{"one", 2, "three"}, []string{"one", "three"}},
		{"one two", []string{"one", "two"}},
		{42, nil},
	} {
		values := map[string]any{"server": map[string]any{"pages": map[string]any{"contact": map[string]any{"antispam": map[string]any{"blocked_words": test.value}}}}}
		got := configuredContactValues(values, "blocked_words")
		if len(got) != len(test.want) {
			t.Fatalf("configuredContactValues(%T) length = %d, want %d", test.value, len(got), len(test.want))
		}
		for index := range got {
			if got[index] != test.want[index] {
				t.Fatalf("configuredContactValues(%T) = %v, want %v", test.value, got, test.want)
			}
		}
	}
}

func TestContactRateLimitCountsOnlyRequestedAttempts(t *testing.T) {
	contactAntispam.Lock()
	previousRates := contactAntispam.rates
	previousStrikes := contactAntispam.strikes
	previousBans := contactAntispam.bans
	previousDuplicates := contactAntispam.duplicates
	previousOrder := contactAntispam.order
	previousBlocked := contactAntispam.blocked
	contactAntispam.rates = nil
	contactAntispam.strikes = nil
	contactAntispam.bans = nil
	contactAntispam.duplicates = nil
	contactAntispam.order = nil
	contactAntispam.blocked = nil
	contactAntispam.Unlock()
	t.Cleanup(func() {
		contactAntispam.Lock()
		contactAntispam.rates = previousRates
		contactAntispam.strikes = previousStrikes
		contactAntispam.bans = previousBans
		contactAntispam.duplicates = previousDuplicates
		contactAntispam.order = previousOrder
		contactAntispam.blocked = previousBlocked
		contactAntispam.Unlock()
	})

	cfg := config.DefaultConfig()
	serverValues := cfg.Values["server"].(map[string]any)
	pages := serverValues["pages"].(map[string]any)
	contact := pages["contact"].(map[string]any)
	contact["antispam"] = map[string]any{"global": 1, "per_email": 0, "per_ip": 0}
	s := New(nil, cfg, "127.0.0.1", "8080", "test", "", "")
	req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8080/server/contact", nil)
	req.RemoteAddr = "192.0.2.90:1234"
	if reason, remaining := s.checkContactRateLimit(req, "user@example.org", false); reason != "" || remaining != 0 {
		t.Fatalf("non-counting rate check = %q, %s; want no limit", reason, remaining)
	}
	if reason, _ := s.checkContactRateLimit(req, "user@example.org", true); reason != "" {
		t.Fatalf("first counted request was limited: %q", reason)
	}
	if reason, remaining := s.checkContactRateLimit(req, "user@example.org", true); reason != "rate_global" || remaining <= 0 {
		t.Fatalf("second counted request = %q, %s; want active global limit", reason, remaining)
	}
}

func TestPreferenceAndTokenValidationHelpers(t *testing.T) {
	tests := []struct {
		value string
		want  bool
	}{
		{"own_" + strings.Repeat("a", 32), true},
		{"own_" + strings.Repeat("a", 31), false},
		{"own_" + strings.Repeat("!", 32), false},
		{"other" + strings.Repeat("a", 31), false},
	}
	for _, test := range tests {
		if got := tokenValid(test.value); got != test.want {
			t.Errorf("tokenValid(%q) = %t, want %t", test.value, got, test.want)
		}
	}

	for _, test := range []struct {
		target string
		want   bool
	}{
		{"/timezones", true},
		{"/timezones?q=America%2FNew_York", true},
		{"", false},
		{"//attacker.example", false},
		{"/\\attacker.example", false},
		{"https://attacker.example", false},
		{"/server/preferences", false},
		{"/server/preferences/tokens", false},
		{"/timezones\r\nLocation: https://attacker.example", false},
	} {
		if got := validPreferencesRedirect(test.target); got != test.want {
			t.Errorf("validPreferencesRedirect(%q) = %t, want %t", test.target, got, test.want)
		}
	}

	for _, test := range []struct{ value, want string }{
		{"ar", "ar"}, {"FR-ca", "fr"}, {"unknown", ""}, {"", ""}, {strings.Repeat("x", 65), ""},
	} {
		if got := canonicalPreferenceLanguage(test.value); got != test.want {
			t.Errorf("canonicalPreferenceLanguage(%q) = %q, want %q", test.value, got, test.want)
		}
	}
	if got := tokenActionTarget("/server/preferences/tokens", "created item", "token-1"); got != "/server/preferences/tokens?notice=created+item#token-1" {
		t.Errorf("tokenActionTarget() = %q", got)
	}
}

func TestConsentCSRFAndSchemeHelpers(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "http://example.test/", nil)
	if state := readConsent(req); !state.Essential || state.Preferences || state.Analytics {
		t.Fatalf("missing consent cookie = %#v", state)
	}
	valid := url.PathEscape(`{"essential":true,"preferences":true,"analytics":false,"timestamp":1}`)
	req.AddCookie(&http.Cookie{Name: "cookie_consent", Value: valid})
	state, ok := readConsentState(req)
	if !ok || !state.Essential || !state.Preferences || state.Analytics {
		t.Fatalf("valid consent state = %#v, valid=%t", state, ok)
	}

	csrfSecret := []byte("01234567890123456789012345678901")
	csrf, err := newCSRFToken(csrfSecret)
	if err != nil {
		t.Fatal(err)
	}
	req = httptest.NewRequest(http.MethodPost, "/", strings.NewReader("csrf_token="+csrf))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(&http.Cookie{Name: "csrf_token", Value: csrf})
	if !csrfRequestValid(req, csrfSecret) {
		t.Fatal("matching CSRF cookie and form token were rejected")
	}
	req = httptest.NewRequest(http.MethodPost, "/", strings.NewReader("csrf_token=wrong"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(&http.Cookie{Name: "csrf_token", Value: csrf})
	if csrfRequestValid(req, csrfSecret) {
		t.Fatal("mismatched CSRF form token was accepted")
	}

	req = httptest.NewRequest(http.MethodGet, "http://example.test/", nil)
	if got := schemeForRequest(req); got != "http" {
		t.Fatalf("plain request scheme = %q", got)
	}
	req = req.WithContext(context.WithValue(req.Context(), trustedProxyContextKey{}, true))
	for _, header := range []string{"X-Forwarded-Proto", "X-Forwarded-Ssl", "X-Url-Scheme"} {
		req.Header.Set(header, map[string]string{"X-Forwarded-Proto": "https, http", "X-Forwarded-Ssl": "on", "X-Url-Scheme": "https"}[header])
		if got := schemeForRequest(req); got != "https" {
			t.Errorf("trusted %s scheme = %q, want https", header, got)
		}
	}
}

func TestCSRFTokenUsesTheConfiguredHMACSecret(t *testing.T) {
	secret := []byte("01234567890123456789012345678901")
	token, err := newCSRFToken(secret)
	if err != nil {
		t.Fatal(err)
	}
	if len(token) != 129 || !validCSRFToken(token, secret) {
		t.Fatalf("signed CSRF token is invalid or has wrong fixed size: %q", token)
	}
	otherSecret := []byte("abcdefghijklmnopqrstuvwxyzABCDEF")
	if validCSRFToken(token, otherSecret) {
		t.Fatal("CSRF token validated under a different secret")
	}
	if validCSRFToken(strings.Replace(token, ".", "a", 1), secret) {
		t.Fatal("malformed CSRF token was accepted")
	}
}

func TestCSRFTokenCookieIsReadableAndHeaderSubmissionWorks(t *testing.T) {
	server := newHealthyTestServer(t)
	request := httptest.NewRequest(http.MethodGet, "http://example.test/", nil)
	response := httptest.NewRecorder()
	token, err := server.ensureCSRFToken(response, request)
	if err != nil {
		t.Fatal(err)
	}
	cookies := response.Result().Cookies()
	if len(cookies) != 1 || cookies[0].Name != "csrf_token" || cookies[0].HttpOnly || cookies[0].SameSite != http.SameSiteStrictMode || len(token) != 129 {
		t.Fatalf("CSRF cookie posture = %#v, token size = %d", cookies, len(token))
	}
	request = httptest.NewRequest(http.MethodPost, "http://example.test/server/preferences", nil)
	request.AddCookie(cookies[0])
	request.Header.Set("X-CSRF-Token", token)
	if !server.csrfRequestValid(request) {
		t.Fatal("matching CSRF header and cookie were rejected")
	}
}

func TestSecuritySubmissionAndSignedTokenValidation(t *testing.T) {
	valid := securitySubmission{
		Name: "Researcher", Email: "researcher@example.org", Component: "API", Severity: "medium",
		Summary: "Time zone response issue", Steps: "Request the affected endpoint", Impact: "Incorrect data",
		CreditPreference: "no", CoordinatedDisclosure: true,
	}
	if field, _ := validateSecuritySubmission(valid); field != "" {
		t.Fatalf("valid report rejected at %q", field)
	}
	for _, test := range []struct {
		name  string
		edit  func(*securitySubmission)
		field string
	}{
		{"missing name", func(s *securitySubmission) { s.Name = " " }, "name"},
		{"too long name", func(s *securitySubmission) { s.Name = strings.Repeat("x", 101) }, "name"},
		{"bidi control", func(s *securitySubmission) { s.Summary += "\u202e" }, "summary"},
		{"email injection", func(s *securitySubmission) { s.Email = "researcher@example.org\r\nBcc:x@example.org" }, "email"},
		{"invalid email", func(s *securitySubmission) { s.Email = "not an email" }, "email"},
		{"invalid severity", func(s *securitySubmission) { s.Severity = "urgent" }, "severity"},
		{"invalid preference", func(s *securitySubmission) { s.CreditPreference = "maybe" }, "credit_preference"},
		{"missing handle", func(s *securitySubmission) { s.CreditPreference = "handle" }, "credit_handle"},
		{"missing agreement", func(s *securitySubmission) { s.CoordinatedDisclosure = false }, "coordinated_disclosure"},
		{"invalid disclosure days", func(s *securitySubmission) { s.DisclosureDays = 366 }, "disclosure_days"},
		{"unsupported key input", func(s *securitySubmission) { s.ResearcherGPG = "http://example.org/key" }, "researcher_gpg"},
		{"unexpected field", func(s *securitySubmission) { s.Type = "abuse" }, "type"},
	} {
		t.Run(test.name, func(t *testing.T) {
			submission := valid
			test.edit(&submission)
			field, _ := validateSecuritySubmission(submission)
			if field != test.field {
				t.Fatalf("validation field = %q, want %q", field, test.field)
			}
		})
	}

	key := []byte("security-token-test-key")
	now := time.Unix(1_700_000_000, 0).UTC()
	issued := strconv.FormatInt(now.Unix()-5, 10)
	nonce := strings.Repeat("a", 32)
	for _, flags := range []string{"", "security"} {
		message := "review|" + issued + "|" + nonce
		value := issued + "." + nonce
		if flags != "" {
			message += "|" + flags
			value += "." + flags
		}
		value += "." + signSecurityToken(key, message)
		gotIssued, gotNonce, gotFlags, ok := parseSignedSecurityToken(value, "review", key, time.Second, time.Minute, now)
		if !ok || gotIssued != issued || gotNonce != nonce || gotFlags != flags {
			t.Fatalf("signed token parse = %q, %q, %q, %t", gotIssued, gotNonce, gotFlags, ok)
		}
		if _, _, _, ok := parseSignedSecurityToken(value+"x", "review", key, time.Second, time.Minute, now); ok {
			t.Fatal("tampered signed token was accepted")
		}
	}
}

func TestSecurityIDAndTrackingHelpers(t *testing.T) {
	s := &Server{}
	if _, err := s.securityIDForWindow(1); err == nil {
		t.Fatal("security ID without database was generated")
	}
	if _, ok := s.validSecurityID("not-a-security-id", time.Now()); ok {
		t.Fatal("malformed security ID was accepted")
	}
	for _, test := range []struct {
		value string
		want  bool
	}{
		{"sec_0123456789abcdef", true},
		{"sec_0123456789abcdeg", false},
		{"sec_0123456789abcde", false},
		{"other0123456789abcdef", false},
	} {
		if got := validTrackingID(test.value); got != test.want {
			t.Errorf("validTrackingID(%q) = %t, want %t", test.value, got, test.want)
		}
	}
	for status, want := range map[string]string{"received": "Received", "triaged": "Triaged", "confirmed": "Confirmed", "patching": "Patching", "disclosed": "Disclosed", "wont_fix": "Won't Fix", "other": "Received"} {
		if got := securityStatusLabel(status); got != want {
			t.Errorf("securityStatusLabel(%q) = %q, want %q", status, got, want)
		}
	}
	if got := removeLogControls("a\r\nb\x7f"); got != "ab" {
		t.Errorf("removeLogControls() = %q", got)
	}
}

func TestConsumeSecurityNonceIsSingleUse(t *testing.T) {
	nonce := "coverage-test-" + strconv.FormatInt(time.Now().UnixNano(), 10)
	t.Cleanup(func() {
		securitySubmissionMu.Lock()
		delete(securitySubmissionNonces, nonce)
		delete(securitySubmissionNonces, nonce+"-expired")
		securitySubmissionMu.Unlock()
	})
	if !consumeSecurityNonce(nonce, 200, 100) {
		t.Fatal("first nonce use was rejected")
	}
	if consumeSecurityNonce(nonce, 300, 101) {
		t.Fatal("replayed nonce was accepted")
	}
	if !consumeSecurityNonce(nonce+"-expired", 100, 101) {
		t.Fatal("expired nonce cleanup prevented a new nonce")
	}
}
