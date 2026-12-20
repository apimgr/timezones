//go:build e2e

package e2e

import (
	"encoding/base64"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/cdproto/fetch"
	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/cdproto/runtime"
	"github.com/chromedp/chromedp"
)

func TestPreviousServiceWorkerIsRemovedFromOrdinaryTab(t *testing.T) {
	ctx, cancel := browserContext(t, false)
	defer cancel()
	oldWorker := `self.addEventListener('install', event => event.waitUntil(caches.open('timezones-cache-previous').then(cache => cache.put('/previous-build', new Response('old build'))))); self.addEventListener('activate', event => event.waitUntil(self.clients.claim())); self.addEventListener('fetch', event => event.respondWith(fetch(event.request).catch(() => new Response('old build'))));`
	var intercept sync.Once
	chromedp.ListenTarget(ctx, func(event any) {
		paused, ok := event.(*fetch.EventRequestPaused)
		if !ok || !strings.HasSuffix(paused.Request.URL, "/sw.js") {
			return
		}
		intercept.Do(func() {
			go func() {
				body := base64.StdEncoding.EncodeToString([]byte(oldWorker))
				_ = chromedp.Run(ctx, fetch.FulfillRequest(paused.RequestID, 200).WithBody(body).WithResponseHeaders([]*fetch.HeaderEntry{{Name: "Content-Type", Value: "application/javascript"}}))
			}()
		})
	})
	if err := chromedp.Run(ctx,
		fetch.Enable().WithPatterns([]*fetch.RequestPattern{{URLPattern: baseURL() + "/sw.js*", ResourceType: network.ResourceTypeScript}}),
		chromedp.Navigate(baseURL()+"/"),
	); err != nil {
		t.Fatal(err)
	}
	var installed bool
	install := fmt.Sprintf(`(async()=>{await navigator.serviceWorker.register(%q,{scope:%q});await navigator.serviceWorker.ready;return true})()`, baseURL()+"/sw.js", baseURL()+"/")
	awaitPromise := func(params *runtime.EvaluateParams) *runtime.EvaluateParams { return params.WithAwaitPromise(true) }
	if err := chromedp.Run(ctx, chromedp.Evaluate(install, &installed, awaitPromise)); err != nil || !installed {
		t.Fatalf("install previous service worker: installed=%t error=%v", installed, err)
	}
	if err := chromedp.Run(ctx, chromedp.Navigate(baseURL()+"/"), chromedp.Sleep(1500*time.Millisecond)); err != nil {
		t.Fatalf("reload ordinary tab: %v", err)
	}
	var state struct {
		Registrations int      `json:"registrations"`
		Caches        []string `json:"caches"`
	}
	check := `(async()=>{const regs=await navigator.serviceWorker.getRegistrations();const caches=await window.caches.keys();return {registrations:regs.filter(reg=>reg.scope.startsWith(location.origin+'/')).length,caches:caches.filter(name=>name.startsWith('timezones-'))}})()`
	if err := chromedp.Run(ctx, chromedp.Evaluate(check, &state, awaitPromise)); err != nil {
		t.Fatal(err)
	}
	if state.Registrations != 0 || len(state.Caches) != 0 {
		t.Fatalf("ordinary tab retained service worker state: registrations=%d caches=%v", state.Registrations, state.Caches)
	}
}

func TestInstalledServiceWorkerRecoversAfterNetworkReturns(t *testing.T) {
	ctx, cancel := browserContext(t, false)
	defer cancel()
	if err := chromedp.Run(ctx,
		emulation.SetEmulatedMedia().WithFeatures([]*emulation.MediaFeature{{Name: "display-mode", Value: "standalone"}}),
		chromedp.Navigate(baseURL()+"/"),
		chromedp.Sleep(time.Second),
	); err != nil {
		t.Fatal(err)
	}
	var registrationReady bool
	install := fmt.Sprintf(`(async()=>{await navigator.serviceWorker.register(%q,{scope:%q});await navigator.serviceWorker.ready;return true})()`, baseURL()+"/sw.js", baseURL()+"/")
	awaitPromise := func(params *runtime.EvaluateParams) *runtime.EvaluateParams { return params.WithAwaitPromise(true) }
	if err := chromedp.Run(ctx, chromedp.Evaluate(install, &registrationReady, awaitPromise)); err != nil || !registrationReady {
		t.Fatalf("install service worker for standalone app: installed=%t error=%v", registrationReady, err)
	}
	if err := chromedp.Run(ctx, chromedp.Navigate(baseURL()+"/"), chromedp.Sleep(time.Second)); err != nil {
		t.Fatalf("load controlled app: %v", err)
	}
	var controlled bool
	if err := chromedp.Run(ctx, chromedp.Evaluate(`navigator.serviceWorker.controller !== null`, &controlled)); err != nil || !controlled {
		t.Fatalf("installed app has no active service worker: controlled=%t error=%v", controlled, err)
	}
	if err := chromedp.Run(ctx,
		network.EmulateNetworkConditions(true, 0, 0, 0),
		chromedp.Sleep(10*time.Second),
		network.EmulateNetworkConditions(false, 0, 0, 0),
		chromedp.Sleep(12*time.Second),
		chromedp.Navigate(baseURL()+"/timezones/utc/America/New_York?service_worker_recovery=1"),
	); err != nil {
		t.Fatalf("offline and recovery sequence: %v", err)
	}
	var body string
	if err := chromedp.Run(ctx, chromedp.Text("body", &body, chromedp.ByQuery)); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(body, "America/New_York") || strings.Contains(body, "You are offline") {
		t.Fatalf("page did not recover after network returned: %q", body)
	}
}
