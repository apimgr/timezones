package app

import (
	"net/http"
	"strings"
)

func i2pOverlayHandler(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		for name := range r.Header {
			lower := strings.ToLower(name)
			if strings.HasPrefix(lower, "x-i2p-") || strings.HasPrefix(lower, "x-forwarded-") || strings.HasPrefix(lower, "x-real-") || strings.HasPrefix(lower, "x-original-") || lower == "forwarded" || lower == "x-url-scheme" {
				r.Header.Del(name)
			}
		}
		r.RemoteAddr = "i2p:global"
		next.ServeHTTP(w, r)
	})
}
