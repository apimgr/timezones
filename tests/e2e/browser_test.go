//go:build e2e

package e2e

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/cdproto/runtime"
	"github.com/chromedp/chromedp"
)

func browserContext(t *testing.T, noJS bool) (context.Context, func()) {
	t.Helper()
	alloc, stopAlloc := chromedp.NewRemoteAllocator(context.Background(), cdpURL())
	ctx, stopBrowser := chromedp.NewContext(alloc, chromedp.WithNewBrowserContext())
	ctx, stopTimeout := context.WithTimeout(ctx, 5*time.Minute)
	if !noJS {
		var failures []string
		var mu sync.Mutex
		requestURLs := make(map[network.RequestID]string)
		chromedp.ListenTarget(ctx, func(event any) {
			mu.Lock()
			defer mu.Unlock()
			switch ev := event.(type) {
			case *network.EventRequestWillBeSent:
				requestURLs[ev.RequestID] = ev.Request.URL
			case *runtime.EventExceptionThrown:
				failures = append(failures, "console exception: "+ev.ExceptionDetails.Error())
			case *runtime.EventConsoleAPICalled:
				if ev.Type == runtime.APITypeError {
					failures = append(failures, "console.error")
				}
			case *network.EventLoadingFailed:
				if !ev.Canceled {
					failures = append(failures, fmt.Sprintf("request failed: url=%s type=%s error=%q blocked=%s", requestURLs[ev.RequestID], ev.Type, ev.ErrorText, ev.BlockedReason))
				}
			}
		})
		if err := chromedp.Run(ctx, network.Enable()); err != nil {
			stopTimeout()
			stopBrowser()
			stopAlloc()
			t.Fatalf("connect to headless-shell: %v", err)
		}
		return ctx, func() {
			if t.Failed() {
				if artifactDir := os.Getenv("E2E_ARTIFACTS"); artifactDir != "" {
					_ = os.MkdirAll(artifactDir, 0700)
					name := strings.NewReplacer("/", "_", " ", "_").Replace(t.Name())
					var screenshot []byte
					var html string
					if chromedp.Run(ctx, chromedp.CaptureScreenshot(&screenshot), chromedp.OuterHTML("html", &html)) == nil {
						_ = os.WriteFile(filepath.Join(artifactDir, name+".png"), screenshot, 0600)
						_ = os.WriteFile(filepath.Join(artifactDir, name+".html"), []byte(html), 0600)
					}
				}
			}
			stopTimeout()
			stopBrowser()
			stopAlloc()
			mu.Lock()
			defer mu.Unlock()
			if len(failures) > 0 {
				t.Errorf("browser console/network failures: %s", strings.Join(failures, "; "))
			}
		}
	}
	if err := chromedp.Run(ctx, network.Enable(), emulation.SetScriptExecutionDisabled(true)); err != nil {
		stopTimeout()
		stopBrowser()
		stopAlloc()
		t.Fatalf("configure no-JS browser: %v", err)
	}
	return ctx, func() { stopTimeout(); stopBrowser(); stopAlloc() }
}

func TestTier2NoJavaScriptNativeTimezoneFlows(t *testing.T) {
	ctx, cancel := browserContext(t, true)
	defer cancel()
	var page string
	if err := chromedp.Run(ctx, chromedp.Navigate(baseURL()+"/"), chromedp.OuterHTML("html", &page)); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"Find a timezone", `name="q"`, `method="get"`, "Browse timezone records"} {
		if !strings.Contains(page, want) {
			t.Fatalf("SSR home missing %q", want)
		}
	}
	searchResponse := make(chan *network.EventResponseReceived, 1)
	chromedp.ListenTarget(ctx, func(event any) {
		if response, ok := event.(*network.EventResponseReceived); ok && strings.Contains(response.Response.URL, "q=America%2FNew_York") {
			select {
			case searchResponse <- response:
			default:
			}
		}
	})
	if err := chromedp.Run(ctx, chromedp.Click(`#homepage-search-q`), chromedp.SendKeys(`#homepage-search-q`, "America/New_York\n")); err != nil {
		t.Fatalf("native search form submit: %v", err)
	}
	select {
	case response := <-searchResponse:
		if response.Response.Status != http.StatusOK {
			t.Fatalf("native search form response status=%d", response.Response.Status)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("native search form did not load its server-rendered result")
	}
	ctx, cancelRoutes := browserContext(t, true)
	defer cancelRoutes()
	ianaURL := baseURL() + "/timezones/utc/America/New_York"
	if err := chromedp.Run(ctx, chromedp.Navigate(ianaURL)); err != nil {
		var location string
		var status int64
		_ = chromedp.Run(ctx, chromedp.Location(&location), chromedp.Evaluate(`performance.getEntriesByType('navigation')[0]?.responseStatus || 0`, &status))
		t.Fatalf("IANA lookup page load error: %v (location=%s status=%d)", err, location, status)
	}
	if err := chromedp.Run(ctx, chromedp.WaitReady("body", chromedp.ByQuery), chromedp.OuterHTML("html", &page)); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(page, "America/New_York") {
		t.Fatal("no-JS IANA lookup did not render the timezone")
	}
	if err := chromedp.Run(ctx, chromedp.Navigate(baseURL()+"/"), chromedp.OuterHTML("html", &page)); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(page, `name="csrf_token"`) {
		t.Fatal("no-JS preference form is missing its CSRF token")
	}
	if err := chromedp.Run(ctx, chromedp.Click(`#cookie-consent form:last-of-type button[type=submit]`), chromedp.WaitNotPresent(`#cookie-consent`)); err != nil {
		t.Fatalf("native cookie consent form: %v", err)
	}
	invalidSearch := baseURL() + "/timezones/search?q=" + url.QueryEscape(strings.Repeat("x", 129))
	if err := chromedp.Run(ctx, chromedp.Navigate(invalidSearch), chromedp.OuterHTML("html", &page)); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(page, "Invalid search") {
		t.Fatal("invalid search did not render a server-side validation message")
	}
	for _, tc := range []struct{ path, want string }{
		{"/timezones/offset/-5", "Eastern Standard Time"}, {"/timezones/abbr/EST", "Eastern Standard Time"},
		{"/timezones/value/Eastern%20Standard%20Time", "America/New_York"}, {"/timezones/random", `class="result-item"`},
		{"/timezones/current/America/New_York", "America/New_York"}, {"/stats", "Timezone records"}, {"/count", "Timezone records"},
	} {
		t.Run(tc.path, func(t *testing.T) {
			if err := chromedp.Run(ctx, chromedp.Navigate(baseURL()+tc.path), chromedp.OuterHTML("html", &page)); err != nil {
				t.Fatalf("no-JS navigation: %v", err)
			}
			if !strings.Contains(page, tc.want) {
				t.Fatalf("page missing %q", tc.want)
			}
		})
	}
}

func TestTier3ThemeLanguageRTLAndMobile(t *testing.T) {
	ctx, cancel := browserContext(t, false)
	defer cancel()
	if err := chromedp.Run(ctx, chromedp.Navigate(baseURL()+"/")); err != nil {
		t.Fatal(err)
	}
	if err := chromedp.Run(ctx, chromedp.Click(`#cookie-consent form:last-of-type button[type=submit]`), chromedp.WaitNotPresent(`#cookie-consent`)); err != nil {
		t.Fatalf("JavaScript cookie consent form: %v", err)
	}
	if err := chromedp.Run(ctx, chromedp.Navigate(baseURL()+"/")); err != nil {
		t.Fatal(err)
	}
	var dark, light, automatic string
	if err := chromedp.Run(ctx, chromedp.Evaluate(`getComputedStyle(document.body).backgroundColor`, &dark)); err != nil {
		t.Fatal(err)
	}
	if err := chromedp.Run(ctx, chromedp.Evaluate(`document.documentElement.className='theme-light'; getComputedStyle(document.body).backgroundColor`, &light)); err != nil {
		t.Fatal(err)
	}
	if err := chromedp.Run(ctx, chromedp.Evaluate(`document.documentElement.className='theme-auto'; getComputedStyle(document.body).backgroundColor`, &automatic)); err != nil {
		t.Fatal(err)
	}
	if dark == light || automatic == "" {
		var diagnostics string
		_ = chromedp.Run(ctx, chromedp.Evaluate(`JSON.stringify({styles: Array.from(document.styleSheets).map(sheet => sheet.href), background: getComputedStyle(document.body).background, variable: getComputedStyle(document.documentElement).getPropertyValue('--color-bg'), rootClass: document.documentElement.className})`, &diagnostics))
		t.Fatalf("computed theme styles did not change: dark=%q light=%q auto=%q page=%s", dark, light, automatic, diagnostics)
	}
	var english, spanish, arabic string
	for _, tc := range []struct {
		lang string
		out  *string
	}{{"en", &english}, {"es", &spanish}, {"ar", &arabic}} {
		if err := chromedp.Run(ctx, chromedp.Navigate(baseURL()+"/?lang="+tc.lang), chromedp.Text("#main-content", tc.out, chromedp.ByQuery)); err != nil {
			t.Fatalf("language %s: %v", tc.lang, err)
		}
	}
	if english == spanish {
		t.Fatal("Spanish switch did not change page text")
	}
	var direction string
	if err := chromedp.Run(ctx, chromedp.Navigate(baseURL()+"/?lang=ar"), chromedp.AttributeValue("html", "dir", &direction, nil, chromedp.ByQuery)); err != nil {
		t.Fatal(err)
	}
	if direction != "rtl" {
		t.Fatalf("Arabic document direction=%q", direction)
	}
	var overflow bool
	if err := chromedp.Run(ctx, chromedp.EmulateViewport(375, 812), chromedp.Navigate(baseURL()+"/"), chromedp.Evaluate(`document.documentElement.scrollWidth > document.documentElement.clientWidth`, &overflow)); err != nil {
		t.Fatal(err)
	}
	if overflow {
		t.Fatal("375x812 viewport has horizontal overflow")
	}
	var errorHTML string
	if err := chromedp.Run(ctx, chromedp.Navigate(baseURL()+"/timezones/search?q="+url.QueryEscape(strings.Repeat("x", 129))), chromedp.OuterHTML("html", &errorHTML)); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(errorHTML, "Invalid search") {
		t.Fatal("JavaScript-enabled browser did not show server validation error")
	}
}

func TestTier3BrowserTimezoneJourneys(t *testing.T) {
	ctx, cancel := browserContext(t, false)
	defer cancel()
	cases := []struct{ name, path, want string }{
		{"timezone collection", "/timezones", "IANA identifiers"},
		{"timezone search", "/timezones/search?q=America%2FNew_York", "America/New_York"},
		{"UTC offset filter", "/timezones/offset/-5", "Eastern Standard Time"},
		{"abbreviation lookup", "/timezones/abbr/EST", "Eastern Standard Time"},
		{"IANA identifier lookup", "/timezones/utc/America/New_York", "America/New_York"},
		{"display-name lookup", "/timezones/value/Eastern%20Standard%20Time", "America/New_York"},
		{"random timezone", "/timezones/random", `class="result-item"`},
		{"current time", "/timezones/current/America/New_York", "America/New_York"},
		{"statistics", "/stats", "Timezone records"},
		{"count", "/count", "Timezone records"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var html string
			if err := chromedp.Run(ctx, chromedp.Navigate(baseURL()+tc.path), chromedp.OuterHTML("html", &html)); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(html, tc.want) {
				t.Fatalf("page missing %q", tc.want)
			}
		})
	}
}

func TestTier3ThemedNotFoundPage(t *testing.T) {
	ctx, cancel := browserContext(t, false)
	defer cancel()
	var html string
	if err := chromedp.Run(ctx, chromedp.Navigate(baseURL()+"/e2e-not-a-route"), chromedp.OuterHTML("html", &html)); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(html, "404:") || !strings.Contains(html, "Return to the home page") {
		t.Fatal("404 response is missing the themed error content or recovery link")
	}
}

func TestTier3InternalCrawlAssetsAndConsole(t *testing.T) {
	ctx, cancel := browserContext(t, false)
	defer cancel()
	seen := make(map[string]bool)
	queue := []string{baseURL() + "/"}
	for len(queue) > 0 && len(seen) < 1000 {
		current := queue[0]
		queue = queue[1:]
		u, err := url.Parse(current)
		if err != nil {
			t.Fatal(err)
		}
		key := u.Path + "?" + u.RawQuery
		for _, route := range []string{"/timezones/current/", "/timezones/utc/"} {
			if strings.HasPrefix(u.Path, route) {
				key = route
				break
			}
		}
		if seen[key] {
			continue
		}
		seen[key] = true
		var links []string
		var status int64
		if err := chromedp.Run(ctx, chromedp.Navigate(current), chromedp.Evaluate(`performance.getEntriesByType('navigation')[0].responseStatus`, &status), chromedp.Evaluate(`Array.from(document.querySelectorAll('a[href]')).map(a=>a.href)`, &links)); err != nil {
			t.Errorf("crawl %s: %v", current, err)
			continue
		}
		if status >= 400 {
			t.Errorf("crawl %s returned HTTP %d", current, status)
		}
		for _, link := range links {
			dest, err := url.Parse(link)
			if err == nil && dest.Host == u.Host && (dest.Scheme == "http" || dest.Scheme == "https") {
				queue = append(queue, dest.String())
			}
		}
	}
	if len(queue) > 0 {
		t.Errorf("internal crawl exceeded 1000 distinct links")
	}
	for _, path := range []string{"/server/docs/swagger", "/server/docs/graphql", "/server/about", "/server/help", "/server/privacy", "/server/terms", "/stats", "/count", "/timezones/random", "/timezones/utc/America/New_York"} {
		if err := chromedp.Run(ctx, chromedp.Navigate(baseURL()+path)); err != nil {
			t.Errorf("page %s: %v", path, err)
		}
	}
	for _, asset := range []string{"/static/css/common.css", "/static/css/components.css", "/static/css/public.css", "/static/css/swagger-theme.css", "/static/vendor/swagger-ui/swagger-ui.css", "/static/vendor/swagger-ui/swagger-ui-bundle.js", "/static/vendor/swagger-ui/swagger-ui-standalone-preset.js", "/static/js/main.js", "/static/js/i18n.js", "/static/js/graphql.js", "/static/js/swagger.js", "/static/favicon.svg", "/manifest.json"} {
		resp, err := http.Get(baseURL() + asset)
		if err != nil {
			t.Errorf("asset %s: %v", asset, err)
			continue
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Errorf("asset %s status=%d", asset, resp.StatusCode)
		}
	}
	time.Sleep(500 * time.Millisecond)
}
