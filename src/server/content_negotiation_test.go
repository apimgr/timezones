package server

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestClientDetection(t *testing.T) {
	tests := []struct {
		name      string
		userAgent string
		wantCLI   bool
		wantText  bool
		wantHTTP  bool
	}{
		{name: "empty agent is an HTTP tool", wantHTTP: true},
		{name: "our client", userAgent: "timezones-cli/1.0.0", wantCLI: true},
		{name: "text browser", userAgent: "Lynx/2.9", wantText: true},
		{name: "w3m", userAgent: "w3m/0.5.3", wantText: true},
		{name: "links", userAgent: "Links (2.29; Linux)", wantText: true},
		{name: "elinks", userAgent: "ELinks/0.18.0", wantText: true},
		{name: "browsh", userAgent: "Browsh/1.8", wantText: true},
		{name: "carbonyl", userAgent: "Carbonyl/0.0.3", wantText: true},
		{name: "netsurf", userAgent: "NetSurf/3.11", wantText: true},
		{name: "curl", userAgent: "curl/8.5.0", wantHTTP: true},
		{name: "httpx", userAgent: "python-httpx/0.27.0", wantHTTP: true},
		{name: "go client", userAgent: "Go-http-client/2.0", wantHTTP: true},
		{name: "axios", userAgent: "axios/1.7.0", wantHTTP: true},
		{name: "postman", userAgent: "PostmanRuntime/7.43.0", wantHTTP: true},
		{name: "browser", userAgent: "Mozilla/5.0"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := isOurCliClient(test.userAgent); got != test.wantCLI {
				t.Errorf("isOurCliClient() = %v, want %v", got, test.wantCLI)
			}
			if got := isTextBrowser(test.userAgent); got != test.wantText {
				t.Errorf("isTextBrowser() = %v, want %v", got, test.wantText)
			}
			if got := isHttpTool(test.userAgent); got != test.wantHTTP {
				t.Errorf("isHttpTool() = %v, want %v", got, test.wantHTTP)
			}
			if got := isNonInteractiveClient(test.userAgent); got != test.wantHTTP {
				t.Errorf("isNonInteractiveClient() = %v, want %v", got, test.wantHTTP)
			}
		})
	}
}

func TestFrontendJSONUsesPairedAPIRoute(t *testing.T) {
	server := newTestServer(t)
	pageRequest := httptest.NewRequest(http.MethodGet, "/timezones", nil)
	pageRequest.Header.Set("Accept", "application/json")
	pageRequest.Header.Set("User-Agent", "Mozilla/5.0")
	pageResponse := httptest.NewRecorder()
	server.Router().ServeHTTP(pageResponse, pageRequest)
	if pageResponse.Code != http.StatusOK || !strings.HasPrefix(pageResponse.Header().Get("Content-Type"), "application/json") {
		t.Fatalf("frontend JSON response = %d %q: %s", pageResponse.Code, pageResponse.Header().Get("Content-Type"), pageResponse.Body)
	}
	apiRequest := httptest.NewRequest(http.MethodGet, "/api/v1/timezones", nil)
	apiRequest.Header.Set("Accept", "application/json")
	apiRequest.Header.Set("User-Agent", "Mozilla/5.0")
	apiResponse := httptest.NewRecorder()
	server.Router().ServeHTTP(apiResponse, apiRequest)
	if pageResponse.Body.String() != apiResponse.Body.String() {
		t.Fatalf("frontend JSON differs from its API route\nfrontend: %s\nAPI: %s", pageResponse.Body, apiResponse.Body)
	}
}

func TestTextBrowsersReceiveTextOnAPIAndNoJSTextOnFrontend(t *testing.T) {
	server := newTestServer(t)
	apiRequest := httptest.NewRequest(http.MethodGet, "/api/v1/server/about", nil)
	apiRequest.Header.Set("User-Agent", "Lynx/2.9")
	apiRequest.Header.Set("Accept", "text/html")
	apiResponse := httptest.NewRecorder()
	server.Router().ServeHTTP(apiResponse, apiRequest)
	if !strings.HasPrefix(apiResponse.Header().Get("Content-Type"), "text/plain") || strings.Contains(apiResponse.Body.String(), `"ok"`) {
		t.Fatalf("text-browser API response = %q %s", apiResponse.Header().Get("Content-Type"), apiResponse.Body)
	}
	pageRequest := httptest.NewRequest(http.MethodGet, "/", nil)
	pageRequest.Header.Set("User-Agent", "Lynx/2.9")
	pageRequest.Header.Set("Accept", "text/html")
	pageResponse := httptest.NewRecorder()
	server.Router().ServeHTTP(pageResponse, pageRequest)
	if pageResponse.Code != http.StatusOK || !strings.HasPrefix(pageResponse.Header().Get("Content-Type"), "text/html") || strings.Contains(pageResponse.Body.String(), "<script") {
		t.Fatalf("text-browser frontend response = %d %q: %s", pageResponse.Code, pageResponse.Header().Get("Content-Type"), pageResponse.Body)
	}
}

func TestAPITxtAliasDispatchesJSONRouteAsPlainText(t *testing.T) {
	server := newTestServer(t)
	request := httptest.NewRequest(http.MethodGet, "/api/v1/server/about.txt", nil)
	request.Header.Set("Accept", "application/json")
	request.Header.Set("User-Agent", "Mozilla/5.0")
	response := httptest.NewRecorder()
	server.Router().ServeHTTP(response, request)
	if response.Code != http.StatusOK || !strings.HasPrefix(response.Header().Get("Content-Type"), "text/plain") || strings.Contains(response.Body.String(), `"ok"`) {
		t.Fatalf("API .txt response = %d %q: %s", response.Code, response.Header().Get("Content-Type"), response.Body)
	}
}

func TestContentNegotiationMiddleware(t *testing.T) {
	base := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"ok":true,"data":{"name":"Timezones"}}`))
		case "/browser":
			_, _ = w.Write([]byte(`<html><body><h1>Timezones</h1><p><a href="/timezones">Browse</a></p><script>alert(1)</script></body></html>`))
		}
	})
	handler := (&Server{}).contentNegotiationMiddleware(base)

	t.Run("HTTP tools receive formatted API text", func(t *testing.T) {
		request := httptest.NewRequest(http.MethodGet, "/api", nil)
		request.Header.Set("User-Agent", "curl/8.5.0")
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if got := response.Header().Get("Content-Type"); !strings.HasPrefix(got, "text/plain") {
			t.Fatalf("content type = %q, want text/plain", got)
		}
		if !strings.Contains(response.Body.String(), "name: Timezones") {
			t.Fatalf("formatted response missing field: %s", response.Body.String())
		}
		if !strings.HasSuffix(response.Body.String(), "\n") || strings.HasSuffix(response.Body.String(), "\n\n") {
			t.Fatalf("formatted response must end with exactly one newline: %q", response.Body.String())
		}
	})

	t.Run("explicit JSON is preserved", func(t *testing.T) {
		request := httptest.NewRequest(http.MethodGet, "/api", nil)
		request.Header.Set("User-Agent", "curl/8.5.0")
		request.Header.Set("Accept", "application/json")
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if got := response.Header().Get("Content-Type"); got != "application/json" {
			t.Fatalf("content type = %q, want application/json", got)
		}
	})

	t.Run("plain text HTML includes headings and link targets", func(t *testing.T) {
		request := httptest.NewRequest(http.MethodGet, "/browser", nil)
		request.Header.Set("Accept", "text/plain")
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		body := response.Body.String()
		if !strings.HasPrefix(response.Header().Get("Content-Type"), "text/plain") {
			t.Fatalf("content type = %q, want text/plain", response.Header().Get("Content-Type"))
		}
		for _, expected := range []string{"═══ Timezones", "Browse [/timezones]"} {
			if !strings.Contains(body, expected) {
				t.Errorf("response missing %q: %s", expected, body)
			}
		}
		if strings.Contains(body, "<html") || strings.Contains(body, "alert(1)") {
			t.Fatalf("response contains markup or script: %s", body)
		}
	})

	t.Run("text browser receives HTML without scripts", func(t *testing.T) {
		request := httptest.NewRequest(http.MethodGet, "/browser", nil)
		request.Header.Set("User-Agent", "Lynx/2.9")
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if !strings.Contains(response.Body.String(), "<html") {
			t.Fatalf("response is not HTML: %s", response.Body.String())
		}
		if strings.Contains(response.Body.String(), "<script") {
			t.Fatalf("response contains script element: %s", response.Body.String())
		}
	})
}

func TestWithSingleTrailingNewline(t *testing.T) {
	for _, test := range []struct {
		input string
		want  string
	}{
		{input: "value", want: "value\n"},
		{input: "value\n", want: "value\n"},
		{input: "value\r\n\n", want: "value\n"},
	} {
		if got := string(withSingleTrailingNewline([]byte(test.input))); got != test.want {
			t.Errorf("withSingleTrailingNewline(%q) = %q, want %q", test.input, got, test.want)
		}
	}
}

func TestHTMLToTextWrapsAtEightyColumns(t *testing.T) {
	text := HTML2TextConverter([]byte("<p>" + strings.Repeat("timezone ", 20) + "</p>"))
	for _, line := range strings.Split(text, "\n") {
		if len([]rune(line)) > 80 {
			t.Errorf("line has %d columns: %q", len([]rune(line)), line)
		}
	}
}

func TestHTML2TextConverterSkipsInteractiveControls(t *testing.T) {
	text := HTML2TextConverter([]byte(`<h1>Contact</h1><form><label>Email</label><input value="private"><button>Send</button></form><p>Public text</p>`))
	if strings.Contains(text, "Email") || strings.Contains(text, "private") || strings.Contains(text, "Send") {
		t.Fatalf("text output retained interactive controls: %s", text)
	}
	if !strings.Contains(text, "Public text") {
		t.Fatalf("text output lost public page content: %s", text)
	}
}

func TestAPIJSONTextSerializerUsesUnifiedEnvelopesAndFieldOrder(t *testing.T) {
	tests := []struct {
		name, body, method, path, want string
	}{
		{
			name:   "success object",
			body:   `{"ok":true,"data":{"second":2,"first":1}}`,
			method: http.MethodGet,
			path:   "/api/v1/server/about",
			want:   "OK: Retrieved successfully\nsecond: 2\nfirst: 1",
		},
		{
			name:   "success list",
			body:   `{"ok":true,"data":[{"value":"EST"},{"value":"PST"}]}`,
			method: http.MethodGet,
			path:   "/api/v1/timezones",
			want:   "OK: 2 items found\nvalue: EST\n\nvalue: PST",
		},
		{
			name:   "error",
			body:   `{"ok":false,"error":"NOT_FOUND","message":"Timezone not found"}`,
			method: http.MethodGet,
			path:   "/api/v1/timezones/utc/Unknown",
			want:   "ERROR: NOT_FOUND: Timezone not found",
		},
		{
			name:   "health object",
			body:   `{"status":"healthy","version":"1.0.0"}`,
			method: http.MethodGet,
			path:   "/api/v1/server/healthz",
			want:   "status: healthy\nversion: 1.0.0",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := apiJSONToText([]byte(test.body), test.method, test.path); got != test.want {
				t.Fatalf("apiJSONToText() = %q, want %q", got, test.want)
			}
		})
	}
}

func TestAPIJSONTextSerializerUsesRoutePrimaryMetadata(t *testing.T) {
	server := newHealthyTestServer(t)
	route, ok := server.routeFor(http.MethodGet, "/api/v1/count")
	if !ok || route.Primary != "count" {
		t.Fatalf("count route metadata = %+v, found=%t", route, ok)
	}
	got := apiJSONToTextWithMetadata([]byte(`{"ok":true,"data":{"count":42}}`), http.MethodGet, route.Path, route.Primary, route.Message)
	if got != "42" {
		t.Fatalf("API text serialization = %q, want 42", got)
	}
}

func TestStaticResponsePathsAreNotConverted(t *testing.T) {
	for _, path := range []string{"/static/css/common.css", "/static/css/components.css", "/static/css/public.css", "/cli/binaries/timezones-cli-linux-amd64", "/sw.js", "/robots.txt", "/sitemap.xml", "/feed.xml"} {
		if !isStaticResponsePath(path) {
			t.Errorf("isStaticResponsePath(%q) = false", path)
		}
	}
	if isStaticResponsePath("/timezones") {
		t.Fatal("frontend route must use negotiated responses")
	}
}
