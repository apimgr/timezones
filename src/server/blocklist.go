package server

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"mime"
	"mime/multipart"
	"net/http"
	"net/url"
	"strings"

	"github.com/apimgr/timezones/src/blocklist"
	"github.com/apimgr/timezones/src/common/i18n"
)

func (s *Server) blocklistMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		manager := s.blocklists
		ip := requestIP(r.RemoteAddr)
		if ip != nil && allowlistedIP(ip, s.currentConfig().Values, func(message string, args ...any) {
			s.warnGeoIP("allowlist:"+fmt.Sprintf(message, args...), message, args...)
		}) {
			next.ServeHTTP(w, r)
			return
		}
		if _, blocked := s.permanentlyBlockedIP(ip); blocked {
			log.Printf("WARN blocked IP denied ip=%s path=%s", ip, r.URL.Path)
			rejectBlocklistRequest(w, r, blocklist.Config{Action: "reject"})
			return
		}
		if s.db != nil && ip != nil {
			blocked, err := s.db.IsIPBlocked(r.Context(), ip.String())
			if err != nil {
				log.Printf("WARN automatic IP block lookup failed: %v", err)
			} else if blocked {
				log.Printf("WARN automatically blocked IP denied ip=%s path=%s", ip, r.URL.Path)
				rejectBlocklistRequest(w, r, blocklist.Config{Action: "reject"})
				return
			}
		}
		if manager == nil {
			next.ServeHTTP(w, r)
			return
		}
		settings := manager.Settings()
		if source, blocked := manager.CheckIP(ip); blocked {
			if settings.LogBlocked {
				log.Printf("WARN blocklist blocked request source=%s ip=%s path=%s", source, ip, r.URL.Path)
			}
			rejectBlocklistRequest(w, r, settings)
			return
		}
		email, targets := requestBlocklistTargets(r)
		if source, blocked := manager.CheckRequestDomains(r.Header.Get("Origin"), r.Header.Get("Referer"), email, targets); blocked {
			if settings.LogBlocked {
				log.Printf("WARN blocklist blocked request source=%s path=%s", source, r.URL.Path)
			}
			rejectBlocklistRequest(w, r, settings)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func rejectBlocklistRequest(w http.ResponseWriter, r *http.Request, settings blocklist.Config) {
	if settings.Action == "drop" {
		if connection, ok := w.(http.Hijacker); ok {
			if socket, _, err := connection.Hijack(); err == nil {
				_ = socket.Close()
				return
			}
		}
		w.Header().Set("Connection", "close")
		w.WriteHeader(444)
		return
	}
	message := strings.TrimSpace(settings.RejectMessage)
	if message == "" {
		message = i18n.Translate(requestLanguage(r), "errors.forbidden")
	}
	respondError(w, http.StatusForbidden, message)
}

func requestBlocklistTargets(r *http.Request) (string, []string) {
	if r == nil || r.Body == nil || r.Method == http.MethodGet || r.Method == http.MethodHead {
		return "", nil
	}
	body, err := io.ReadAll(r.Body)
	r.Body = io.NopCloser(bytes.NewReader(body))
	if err != nil {
		return "", nil
	}
	mediaType, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	fields := url.Values{}
	if mediaType == "application/x-www-form-urlencoded" || mediaType == "multipart/form-data" {
		if mediaType == "multipart/form-data" {
			if _, params, parseErr := mime.ParseMediaType(r.Header.Get("Content-Type")); parseErr == nil {
				if boundary := params["boundary"]; boundary != "" {
					reader := multipart.NewReader(bytes.NewReader(body), boundary)
					for {
						part, nextErr := reader.NextPart()
						if nextErr != nil {
							break
						}
						if part.FormName() != "" {
							value, readErr := io.ReadAll(part)
							if readErr == nil {
								fields.Add(part.FormName(), string(value))
							}
						}
						_ = part.Close()
					}
				}
			}
		} else if parsed, parseErr := url.ParseQuery(string(body)); parseErr == nil {
			fields = parsed
		}
	} else if mediaType == "application/json" {
		var value any
		if json.Unmarshal(body, &value) == nil {
			collectBlocklistFields(value, "", &fields)
		}
	}
	var email string
	var targets []string
	for key, values := range fields {
		lowerKey := strings.ToLower(key)
		for _, value := range values {
			if lowerKey == "email" || strings.HasSuffix(lowerKey, "_email") {
				if email == "" {
					email = value
				}
			}
			if lowerKey == "url" || strings.HasSuffix(lowerKey, "_url") || strings.Contains(lowerKey, "webhook") || strings.Contains(lowerKey, "destination") || strings.Contains(lowerKey, "link") {
				targets = append(targets, value)
			}
		}
	}
	return email, targets
}

func collectBlocklistFields(value any, key string, fields *url.Values) {
	switch typed := value.(type) {
	case map[string]any:
		for childKey, child := range typed {
			collectBlocklistFields(child, childKey, fields)
		}
	case []any:
		for _, child := range typed {
			collectBlocklistFields(child, key, fields)
		}
	case string:
		(*fields).Add(key, typed)
	}
}
