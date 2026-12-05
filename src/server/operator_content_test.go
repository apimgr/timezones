package server

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestOperatorHTMLFormatsSanitizationAndLocalization(t *testing.T) {
	s := newTestServer(t)
	setOperatorTestContent(s, map[string]any{
		"about": map[string]any{
			"format": "md",
			"body":   map[string]any{"default": "# Default", "fr": "# Bonjour\n\n[contact](/server/contact)"},
		},
		"footer": map[string]any{"format": "html", "body": `<h1>Brand</h1><code>code stripped</code><script>alert(1)</script><a href="javascript:alert(1)">unsafe</a><a href="https://example.com" target="_blank">safe</a>`},
	})
	r := httptest.NewRequest("GET", "/server/about", nil)
	r.Header.Set("Accept-Language", "fr")
	r = r.WithContext(context.WithValue(r.Context(), languageContextKey{}, "fr"))
	got := string(s.operatorHTML(r, "about"))
	for _, want := range []string{"<h3>Bonjour</h3>", "<p>contact</p>"} {
		if !strings.Contains(got, want) {
			t.Errorf("operatorHTML(about) = %q, want %q", got, want)
		}
	}
	if strings.Contains(got, "href=\"/server/contact\"") || strings.Contains(got, "<script>") {
		t.Fatalf("operatorHTML(about) retained forbidden content: %q", got)
	}
	footer := string(s.operatorHTML(r, "footer"))
	if strings.Contains(footer, "<h1>") || !strings.Contains(footer, "<h3>Brand</h3>") || strings.Contains(footer, "<code>") || strings.Contains(footer, "javascript:") || strings.Contains(footer, "<script>") || !strings.Contains(footer, `rel="noopener noreferrer"`) {
		t.Fatalf("operatorHTML(footer) was not sanitized and shifted: %q", footer)
	}
}

func TestApplicationFooterOverlayRowsAreConditionalAndOrdered(t *testing.T) {
	s := newTestServer(t)
	s.config.Values["server"].(map[string]any)["tor"] = map[string]any{"expose": true}
	s.config.Values["server"].(map[string]any)["i2p"] = map[string]any{"expose": true}
	s.SetOverlayStatus(
		func() any {
			return map[string]any{"enabled": true, "running": true, "hostname": "exampleonionaddress.onion"}
		},
		func() any {
			return map[string]any{"enabled": true, "running": true, "hostname": "exampleb32address.b32.i2p"}
		},
	)
	response := httptest.NewRecorder()
	serveTestRequest(s, response, httptest.NewRequest("GET", "/", nil))
	body := response.Body.String()
	positions := []int{
		strings.Index(body, `class="footer-onion"`),
		strings.Index(body, `class="footer-i2p"`),
		strings.Index(body, `class="footer-links"`),
		strings.Index(body, `class="footer-application-branding"`),
		strings.Index(body, `class="footer-build"`),
	}
	for index, position := range positions {
		if position < 0 || (index > 0 && position <= positions[index-1]) {
			t.Fatalf("footer rows are missing or out of order: %v", positions)
		}
	}
	withoutOverlay := httptest.NewRecorder()
	serveTestRequest(newTestServer(t), withoutOverlay, httptest.NewRequest("GET", "/", nil))
	if strings.Contains(withoutOverlay.Body.String(), `class="footer-onion"`) || strings.Contains(withoutOverlay.Body.String(), `class="footer-i2p"`) {
		t.Fatal("disabled overlay address rows were rendered")
	}
}

func TestOperatorHTMLRejectsInvalidAndOversizedContent(t *testing.T) {
	s := newTestServer(t)
	content := map[string]any{}
	setOperatorTestContent(s, content)
	content["about"] = map[string]any{"format": "unknown", "body": "ignored"}
	r := httptest.NewRequest("GET", "/server/about", nil)
	if got := s.operatorHTML(r, "about"); got != "" {
		t.Fatalf("invalid format returned content %q", got)
	}
	content["about"] = map[string]any{"format": "md", "body": strings.Repeat("x", maxOperatorBodyBytes+1)}
	if got := s.operatorHTML(r, "about"); got != "" {
		t.Fatalf("oversized content returned %q", got)
	}
	if got := s.operatorHTML(r, "unknown"); got != "" {
		t.Fatalf("unknown content key returned %q", got)
	}
}

func TestOperatorContentRendersOnServerPages(t *testing.T) {
	s := newTestServer(t)
	setOperatorTestContent(s, map[string]any{
		"header":  map[string]any{"format": "html", "body": `<span id="header-marker">Header operator</span>`},
		"about":   map[string]any{"format": "md", "body": "**About operator**"},
		"privacy": map[string]any{"format": "txt", "body": "Privacy operator"},
		"footer":  map[string]any{"format": "html", "body": `<p>Footer operator</p>`},
		"terms":   map[string]any{"format": "txt", "body": "Terms operator"},
	})
	for _, test := range []struct {
		path   string
		marker string
	}{
		{path: "/server/about", marker: "About operator"},
		{path: "/server/privacy", marker: "Privacy operator"},
		{path: "/server/terms", marker: "Terms operator"},
	} {
		req := httptest.NewRequest("GET", test.path, nil)
		res := httptest.NewRecorder()
		serveTestRequest(s, res, req)
		if res.Code != 200 || !strings.Contains(res.Body.String(), test.marker) {
			t.Errorf("GET %s = %d without configured marker %q", test.path, res.Code, test.marker)
		}
		body := res.Body.String()
		header := strings.Index(body, `id="header-marker"`)
		actions := strings.Index(body, `class="site-header-actions"`)
		footer := strings.Index(body, "Footer operator")
		footerNav := strings.Index(body, `<footer id="main-footer" class="site-footer">`)
		footerClose := -1
		if footerNav >= 0 {
			footerClose = strings.Index(body[footerNav:], "</footer>")
		}
		if header < actions || footer < footerNav || footerClose < 0 || footer >= footerNav+footerClose {
			t.Errorf("GET %s did not place operator header/footer in their required locations", test.path)
		}
	}
	terms := httptest.NewRecorder()
	serveTestRequest(s, terms, httptest.NewRequest("GET", "/server/terms", nil))
	if strings.Contains(terms.Body.String(), "terms-acceptable-use") {
		t.Fatal("custom terms content did not override the built-in terms sections")
	}
	privacy := httptest.NewRecorder()
	serveTestRequest(s, privacy, httptest.NewRequest("GET", "/server/privacy", nil))
	privacyBody := privacy.Body.String()
	operatorPosition := strings.Index(privacyBody, "Privacy operator")
	contactPosition := strings.Index(privacyBody, `id="contact"`)
	if operatorPosition < 0 || contactPosition < 0 || operatorPosition > contactPosition {
		t.Fatalf("custom privacy content position = %d, Contact position = %d", operatorPosition, contactPosition)
	}
}

func TestOperatorHeaderFragmentIsLastAndPreservesSharedChrome(t *testing.T) {
	s := newTestServer(t)
	withoutFragment := httptest.NewRecorder()
	serveTestRequest(s, withoutFragment, httptest.NewRequest("GET", "/server/about", nil))
	setOperatorTestContent(s, map[string]any{
		"header": map[string]any{"format": "html", "body": `<span id="header-marker">Header operator</span>`},
	})
	withFragment := httptest.NewRecorder()
	request := httptest.NewRequest("GET", "/server/about", nil)
	for _, cookie := range withoutFragment.Result().Cookies() {
		request.AddCookie(cookie)
	}
	serveTestRequest(s, withFragment, request)

	headerMarkup := func(body string) string {
		start := strings.Index(body, `<header`)
		if start < 0 {
			t.Fatal("rendered page has no header")
		}
		end := strings.Index(body[start:], `</header>`)
		if end < 0 {
			t.Fatal("rendered page has an unterminated header")
		}
		return body[start : start+end+len(`</header>`)]
	}
	plainHeader := headerMarkup(withoutFragment.Body.String())
	configuredHeader := headerMarkup(withFragment.Body.String())
	fragment := `<span id="header-marker">Header operator</span>`
	if strings.Count(configuredHeader, fragment) != 1 {
		t.Fatalf("configured header contains %d operator fragments; want one", strings.Count(configuredHeader, fragment))
	}
	fragmentEnd := strings.Index(configuredHeader, fragment) + len(fragment)
	closingHeader := strings.LastIndex(configuredHeader, `</header>`)
	if strings.TrimSpace(configuredHeader[fragmentEnd:closingHeader]) != "" {
		t.Fatal("operator fragment is not the final content in the shared header")
	}
	if got := strings.Replace(configuredHeader, fragment, "", 1); got != plainHeader {
		t.Fatal("configuring the operator fragment changed other shared header content")
	}
}

func TestAboutAndTermsAPIReturnConfiguredSourceFormats(t *testing.T) {
	s := newTestServer(t)
	setOperatorTestContent(s, map[string]any{
		"about": map[string]any{"format": "html", "body": map[string]any{"default": `<p>About {project_name}</p>`, "fr": `<p>À propos</p>`}},
		"terms": map[string]any{"format": "txt", "body": "Terms {project_version}"},
	})
	for _, test := range []struct {
		name, format, content string
		handler               func(http.ResponseWriter, *http.Request)
	}{
		{name: "about", format: "html", content: "<p>About timezones</p>", handler: s.handleAboutAPI},
		{name: "terms", format: "text", content: "Terms 1.0.0-test", handler: s.handleTermsAPI},
	} {
		recorder := httptest.NewRecorder()
		test.handler(recorder, httptest.NewRequest("GET", "/api/v1/server/"+test.name, nil))
		var envelope struct {
			Data map[string]any `json:"data"`
		}
		if err := json.Unmarshal(recorder.Body.Bytes(), &envelope); err != nil {
			t.Fatalf("decode %s API response: %v", test.name, err)
		}
		if envelope.Data["format"] != test.format || envelope.Data["content"] != test.content {
			t.Errorf("%s API content = (%v, %v), want (%q, %q)", test.name, envelope.Data["format"], envelope.Data["content"], test.format, test.content)
		}
	}
}

func TestInfoAPIDefaultContentUsesMarkdown(t *testing.T) {
	s := newTestServer(t)
	for _, test := range []struct {
		name, marker string
		handler      func(http.ResponseWriter, *http.Request)
	}{
		{name: "about", marker: "## Features", handler: s.handleAboutAPI},
		{name: "terms", marker: "## Governing law", handler: s.handleTermsAPI},
	} {
		recorder := httptest.NewRecorder()
		test.handler(recorder, httptest.NewRequest("GET", "/api/v1/server/"+test.name, nil))
		var envelope struct {
			Data map[string]any `json:"data"`
		}
		if err := json.Unmarshal(recorder.Body.Bytes(), &envelope); err != nil {
			t.Fatalf("decode %s API response: %v", test.name, err)
		}
		if envelope.Data["format"] != "markdown" || !strings.Contains(envelope.Data["content"].(string), test.marker) {
			t.Errorf("%s API did not return default Markdown content: %#v", test.name, envelope.Data)
		}
	}
}

func setOperatorTestContent(s *Server, content map[string]any) {
	s.config.Values = map[string]any{"server": map[string]any{"branding": map[string]any{"content": content}}}
}
