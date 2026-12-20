package server

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestURLNormalizeMiddleware(t *testing.T) {
	var gotPath string
	handler := URLNormalizeMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		w.WriteHeader(http.StatusNoContent)
	}))
	req := httptest.NewRequest(http.MethodGet, "/server//admin///settings/", nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusNoContent || gotPath != "/server/admin/settings/" {
		t.Fatalf("normalized request = status %d path %q", rec.Code, gotPath)
	}
}

func TestPathSecurityMiddlewareBlocksTraversal(t *testing.T) {
	for _, test := range []struct {
		name    string
		path    string
		rawPath string
	}{
		{name: "decoded traversal", path: "/static/../server/admin"},
		{name: "encoded traversal", path: "/static/../server/admin", rawPath: "/static/%2e%2e/server/admin"},
		{name: "embedded dots", path: "/static/..../secret"},
	} {
		t.Run(test.name, func(t *testing.T) {
			called := false
			handler := PathSecurityMiddleware(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
				called = true
			}))
			req := httptest.NewRequest(http.MethodGet, "/", nil)
			req.URL.Path = test.path
			req.URL.RawPath = test.rawPath
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			if called || rec.Code != http.StatusBadRequest {
				t.Fatalf("handler called=%t status=%d, want blocked 400", called, rec.Code)
			}
		})
	}
}

func TestPathSecurityMiddlewareIsInstalledOnServer(t *testing.T) {
	s := newTestServer(t)
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.URL.Path = "/static/../server/healthz"
	rec := httptest.NewRecorder()
	s.router.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("traversal response status = %d, want 400", rec.Code)
	}
	if rec.Header().Get("X-Request-ID") == "" {
		t.Fatal("traversal response is missing X-Request-ID")
	}

	req = httptest.NewRequest(http.MethodGet, "/", nil)
	req.URL.Path = "/server//healthz"
	rec = httptest.NewRecorder()
	s.router.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("normalized health response status = %d, want 200", rec.Code)
	}
}
