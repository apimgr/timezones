package server

import (
	"net/http"
	"path"
	"strings"
)

// URLNormalizeMiddleware collapses repeated slashes and preserves a trailing
// slash before route matching.
func URLNormalizeMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		original := r.URL.Path
		rawPath := r.URL.RawPath
		if strings.Contains(original, "..") || strings.Contains(rawPath, "..") || strings.Contains(strings.ToLower(rawPath), "%2e") {
			next.ServeHTTP(w, r)
			return
		}
		cleaned := path.Clean(original)
		if !strings.HasPrefix(cleaned, "/") {
			cleaned = "/" + cleaned
		}
		if original != "/" && strings.HasSuffix(original, "/") && !strings.HasSuffix(cleaned, "/") {
			cleaned += "/"
		}
		r.URL.Path = cleaned
		next.ServeHTTP(w, r)
	})
}

// PathSecurityMiddleware blocks encoded and decoded traversal before routing.
func PathSecurityMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		original := r.URL.Path
		rawPath := r.URL.RawPath
		if rawPath == "" {
			rawPath = original
		}
		if strings.Contains(original, "..") || strings.Contains(rawPath, "..") || strings.Contains(strings.ToLower(rawPath), "%2e") {
			http.Error(w, http.StatusText(http.StatusBadRequest), http.StatusBadRequest)
			return
		}
		next.ServeHTTP(w, r)
	})
}
