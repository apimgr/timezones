package server

import (
	"fmt"
	"net/http"
)

type headResponseWriter struct {
	header http.Header
	status int
	bytes  int
}

func (w *headResponseWriter) Header() http.Header { return w.header }

func (w *headResponseWriter) WriteHeader(status int) {
	if w.status == 0 {
		w.status = status
	}
}

func (w *headResponseWriter) Write(body []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	w.bytes += len(body)
	return len(body), nil
}

func headOnly(handler http.HandlerFunc) http.HandlerFunc {
	return func(response http.ResponseWriter, request *http.Request) {
		captured := &headResponseWriter{header: make(http.Header)}
		handler(captured, request)
		for name, values := range captured.header {
			for _, value := range values {
				response.Header().Add(name, value)
			}
		}
		if response.Header().Get("Content-Length") == "" {
			response.Header().Set("Content-Length", fmt.Sprint(captured.bytes))
		}
		status := captured.status
		if status == 0 {
			status = http.StatusOK
		}
		response.WriteHeader(status)
	}
}
