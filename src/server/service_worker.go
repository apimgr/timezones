package server

import (
	"net/http"
	"strings"
)

const serviceWorkerTemplate = `const APP_NAME = '{{app_name}}';
const CACHE_VERSION = '{{asset_stamp}}';
const BASE_URL = '{{baseurl}}';
const CACHE_NAME = APP_NAME + '-cache-' + CACHE_VERSION;
const STRINGS_CACHE = APP_NAME + '-offline-strings';
const PRECACHE_ASSETS = [
  BASE_URL + '/static/css/common.css?v={{asset_stamp}}',
  BASE_URL + '/static/css/components.css?v={{asset_stamp}}',
  BASE_URL + '/static/css/public.css?v={{asset_stamp}}',
  BASE_URL + '/static/js/main.js?v={{asset_stamp}}',
  BASE_URL + '/static/js/i18n.js?v={{asset_stamp}}',
  BASE_URL + '/static/images/icon.svg?v={{asset_stamp}}'
];
const NAV_TIMEOUT_MS = 8000;
let currentVariant = '';
const DEFAULT_STRINGS = {
  lang: 'en',
  dir: 'ltr',
  title: 'Offline',
  heading: 'You are offline',
  message: 'This page could not be loaded and no cached copy is available. Check your connection and try again.',
  unavailable_title: 'Unavailable',
  unavailable_heading: 'This page could not be loaded',
  unavailable_message: 'The site did not respond. It may be restarting; this page tries again automatically.',
  reload: 'Reload'
};

self.addEventListener('install', event => {
  event.waitUntil(caches.open(CACHE_NAME).then(cache => cache.addAll(PRECACHE_ASSETS)));
});

self.addEventListener('activate', event => {
  event.waitUntil(
    caches.keys()
      .then(keys => Promise.all(keys
        .filter(key => key.startsWith(APP_NAME + '-cache-') && key !== CACHE_NAME)
        .map(key => caches.delete(key))))
      .then(() => self.clients.claim())
  );
});

self.addEventListener('message', event => {
  if (event.data?.type === 'SKIP_WAITING') self.skipWaiting();
  if (event.data?.type === 'OFFLINE_VARIANT' && typeof event.data.variant === 'string' && /^[a-z0-9_-]+\.[a-z0-9-]+\.[a-f0-9]{8}$/.test(event.data.variant)) {
    currentVariant = event.data.variant;
    event.waitUntil(caches.open(CACHE_NAME).then(cache => cache.put(
      new URL('/__offline/current-variant', self.location.origin),
      new Response(currentVariant, { headers: { 'Content-Type': 'text/plain' } })
    )).catch(() => {}));
  }
});

function offlineKey(variant, url) {
  return new Request(new URL('/__offline/' + variant + url.pathname + url.search, self.location.origin));
}

function offlineCopy(response) {
  const headers = new Headers(response.headers);
  headers.delete('Vary');
  return new Response(response.clone().body, {
    status: response.status,
    statusText: response.statusText,
    headers
  });
}

async function deleteOfflinePath(url) {
  const cache = await caches.open(CACHE_NAME);
  const keys = await cache.keys();
  const suffix = url.pathname + url.search;
  await Promise.all(keys.filter(key => {
    const cachedURL = new URL(key.url);
    return cachedURL.pathname.startsWith('/__offline/') && (cachedURL.pathname + cachedURL.search).endsWith(suffix);
  }).map(key => cache.delete(key)));
}

async function getOfflineVariant() {
  if (currentVariant) return currentVariant;
  const cache = await caches.open(CACHE_NAME);
  const stored = await cache.match(new URL('/__offline/current-variant', self.location.origin));
  const variant = stored ? await stored.text() : '';
  return /^[a-z0-9_-]+\.[a-z0-9-]+\.[a-f0-9]{8}$/.test(variant) ? variant : '';
}

function withTimeout(promise, milliseconds) {
  return new Promise((resolve, reject) => {
    const timer = setTimeout(() => reject(new Error('navigation timeout')), milliseconds);
    promise.then(
      value => { clearTimeout(timer); resolve(value); },
      error => { clearTimeout(timer); reject(error); }
    );
  });
}

function escapeHTML(value) {
  return String(value).replace(/[&<>\"]/g, character => ({
    '&': '&amp;', '<': '&lt;', '>': '&gt;', '\"': '&quot;'
  })[character]);
}

async function offlineFallbackResponse(url) {
  let strings = DEFAULT_STRINGS;
  try {
    const cache = await caches.open(STRINGS_CACHE);
    const stored = await cache.match(BASE_URL + '/offline-strings.json');
    if (stored) strings = Object.assign({}, DEFAULT_STRINGS, await stored.json());
  } catch (_) {
    strings = DEFAULT_STRINGS;
  }
  const offline = self.navigator.onLine === false;
  const title = offline ? strings.title : strings.unavailable_title;
  const heading = offline ? strings.heading : strings.unavailable_heading;
  const message = offline ? strings.message : strings.unavailable_message;
  const target = url ? url.pathname + url.search : '/';
  const html = '<!doctype html><html lang="' + escapeHTML(strings.lang) + '" dir="' + escapeHTML(strings.dir) + '">' +
    '<head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">' +
    '<meta name="color-scheme" content="dark light"><meta http-equiv="refresh" content="10"><title>' +
    escapeHTML(title) + '</title></head><body><main><h1>' + escapeHTML(heading) + '</h1><p>' +
    escapeHTML(message) + '</p><p><a href="' + escapeHTML(target) + '">' +
    escapeHTML(strings.reload) + '</a></p></main></body></html>';
  return new Response(html, {
    status: 503,
    statusText: 'Service Unavailable',
    headers: { 'Content-Type': 'text/html; charset=utf-8' }
  });
}

async function fetchNavigation(request) {
  try {
    return await withTimeout(fetch(request), NAV_TIMEOUT_MS);
  } catch (_) {
    return withTimeout(fetch(request), NAV_TIMEOUT_MS);
  }
}

self.addEventListener('fetch', event => {
  const request = event.request;
  const url = new URL(request.url);
  if (request.method !== 'GET' || url.origin !== self.location.origin) return;
  if (BASE_URL && !url.pathname.startsWith(BASE_URL + '/')) return;
  const path = BASE_URL ? url.pathname.slice(BASE_URL.length) : url.pathname;
  if (path.startsWith('/api/')) return;

  if (request.mode === 'navigate') {
    event.respondWith(
      fetchNavigation(request)
        .then(response => {
          if (response.redirected) {
            event.waitUntil(deleteOfflinePath(url).catch(() => {}));
            return response;
          }
          const variant = response.headers.get('X-Offline-Variant') || '';
          if (response.ok && !response.redirected && response.headers.get('X-Offline-Cache') === 'public' && variant) {
            const copy = offlineCopy(response);
            event.waitUntil(caches.open(CACHE_NAME).then(cache => cache.put(offlineKey(variant, url), copy)).catch(() => {}));
          } else {
            event.waitUntil(deleteOfflinePath(url).catch(() => {}));
          }
          return response;
        })
        .catch(async () => {
          try {
            const variant = await getOfflineVariant();
            const cached = variant ? await (await caches.open(CACHE_NAME)).match(offlineKey(variant, url)) : undefined;
            if (cached) return cached;
          } catch (_) {
            // A cache failure must still lead to the synthesized offline response.
          }
          return offlineFallbackResponse(url);
        })
    );
    return;
  }

  if (path === '/static/css/runtime.css' || path === '/static/css/swagger-theme.css' || path === '/static/css/graphql-theme.css') {
    event.respondWith(
      fetch(request).then(response => {
        if (response.ok && !response.redirected) {
          event.waitUntil(caches.open(CACHE_NAME).then(cache => cache.put(request, response.clone())).catch(() => {}));
        }
        return response;
      }).catch(async () => (await caches.match(request)) || new Response('', { status: 504, statusText: 'Gateway Timeout' }))
    );
    return;
  }

  if (path.startsWith('/static/')) {
    event.respondWith(
      caches.match(request)
        .then(cached => cached || fetch(request).then(response => {
          if (response.ok && !response.redirected) {
            const copy = response.clone();
            event.waitUntil(caches.open(CACHE_NAME).then(cache => cache.put(request, copy)).catch(() => {}));
          }
          return response;
        }))
        .catch(() => new Response('', { status: 504, statusText: 'Gateway Timeout' }))
    );
    return;
  }

  event.respondWith(
    fetch(request)
      .catch(async () => (await caches.match(request))
        || new Response('', { status: 504, statusText: 'Gateway Timeout' }))
  );
});
`

func (s *Server) handleServiceWorker(w http.ResponseWriter, r *http.Request) {
	stamp := s.assetStamp()
	script := strings.NewReplacer("{{app_name}}", "timezones", "{{asset_stamp}}", stamp, "{{baseurl}}", s.baseURL(r)).Replace(serviceWorkerTemplate)
	w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	etag := `"` + stamp + `-sw"`
	w.Header().Set("ETag", etag)
	if ifNoneMatch(r.Header, etag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	_, _ = w.Write([]byte(script))
}
