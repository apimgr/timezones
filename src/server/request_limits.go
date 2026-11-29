package server

import (
	"net/http"
	"strings"
)

const (
	maxRequestTargetBytes = 8192
	maxRequestBodyBytes   = 10 << 20
)

func (s *Server) requestLimitsMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if len(r.URL.RequestURI()) > maxRequestTargetBytes {
			s.writeRequestLimitError(w, r, http.StatusRequestURITooLong, "Request target is too long")
			return
		}
		if r.ContentLength > maxRequestBodyBytes {
			s.writeRequestLimitError(w, r, http.StatusRequestEntityTooLarge, "Request body is too large")
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, maxRequestBodyBytes)
		next.ServeHTTP(w, r)
	})
}

func (s *Server) writeRequestLimitError(w http.ResponseWriter, r *http.Request, status int, message string) {
	if strings.HasPrefix(r.URL.Path, "/api/") {
		respondError(w, status, message)
		return
	}
	s.renderPageError(w, r, status, http.StatusText(status), message)
}
