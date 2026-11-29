package server

import (
	"context"
	"net/http"
	"strings"

	"github.com/apimgr/timezones/src/common/i18n"
	"golang.org/x/text/language"
)

type languageContextKey struct{}

func languageMiddleware(next http.Handler) http.Handler {
	return languageMiddlewareWithSettings(next, "en", nil)
}

func (s *Server) languageMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defaultLanguage, available := s.languageSettings()
		languageMiddlewareWithSettings(next, defaultLanguage, available).ServeHTTP(w, r)
	})
}

func (s *Server) languageSettings() (string, []string) {
	defaultLanguage := "en"
	var available []string
	if cfg := s.configSnapshot.Load(); cfg != nil {
		if value, ok := cfg.Server.I18N["default_language"].(string); ok && isEnabledLanguage(value, configuredLanguages(cfg.Server.I18N["available_languages"])) {
			defaultLanguage = strings.ToLower(value)
		}
		available = configuredLanguages(cfg.Server.I18N["available_languages"])
	}
	return defaultLanguage, available
}

func languageMiddlewareWithSettings(next http.Handler, defaultLanguage string, available []string) http.Handler {
	if !i18n.IsSupported(defaultLanguage) || !languageEnabled(defaultLanguage, available) {
		defaultLanguage = "en"
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		lang := ""
		if requested := r.URL.Query().Get("lang"); requested != "" {
			if languageEnabled(requested, available) {
				lang = strings.ToLower(requested)
				if readConsent(r).Preferences {
					setPreferenceCookie(w, r, "lang", lang, 365*24*60*60)
				}
			} else {
				lang = "en"
			}
		} else {
			if readConsent(r).Preferences {
				if cookie, err := r.Cookie("lang"); err == nil && languageEnabled(cookie.Value, available) {
					lang = strings.ToLower(cookie.Value)
				}
			}
			if lang == "" {
				lang = matchAcceptLanguage(r.Header.Get("Accept-Language"), available)
			}
			if lang == "" {
				lang = defaultLanguage
			}
		}
		w.Header().Set("Content-Language", lang)
		w.Header().Add("Vary", "Accept-Language")
		ctx := context.WithValue(r.Context(), languageContextKey{}, lang)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

func configuredLanguages(raw any) []string {
	values, ok := raw.([]any)
	if !ok {
		return nil
	}
	languages := make([]string, 0, len(values))
	for _, value := range values {
		code, ok := value.(string)
		if ok && i18n.IsSupported(strings.ToLower(code)) {
			languages = append(languages, strings.ToLower(code))
		}
	}
	return languages
}

func (s *Server) enabledLanguages() []i18n.Locale {
	var available []string
	if cfg := s.configSnapshot.Load(); cfg != nil {
		available = configuredLanguages(cfg.Server.I18N["available_languages"])
	}
	locales := i18n.Languages()
	if len(available) == 0 {
		return locales
	}
	enabled := make([]i18n.Locale, 0, len(available))
	for _, locale := range locales {
		if languageEnabled(locale.Code, available) {
			enabled = append(enabled, locale)
		}
	}
	return enabled
}

func (s *Server) languageAvailable(code string) bool {
	if cfg := s.configSnapshot.Load(); cfg != nil {
		return languageEnabled(code, configuredLanguages(cfg.Server.I18N["available_languages"]))
	}
	return i18n.IsSupported(strings.ToLower(strings.TrimSpace(code)))
}

func (s *Server) handleLocale(w http.ResponseWriter, r *http.Request) {
	code := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/locales/"), ".json")
	if !s.languageAvailable(code) || code == "" || strings.Contains(code, "/") {
		http.NotFound(w, r)
		return
	}
	data, ok := i18n.LocaleJSON(code)
	if !ok {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "public, max-age=86400")
	_, _ = w.Write(data)
}

func languageEnabled(code string, available []string) bool {
	code = strings.ToLower(strings.TrimSpace(code))
	if !i18n.IsSupported(code) {
		return false
	}
	if len(available) == 0 {
		return true
	}
	for _, language := range available {
		if strings.EqualFold(code, language) {
			return true
		}
	}
	return false
}

func isEnabledLanguage(code string, available []string) bool {
	return languageEnabled(code, available)
}

func matchAcceptLanguage(header string, configured ...[]string) string {
	if strings.TrimSpace(header) == "" {
		return ""
	}
	tags, _, err := language.ParseAcceptLanguage(header)
	if err != nil || len(tags) == 0 {
		return ""
	}
	supported := make([]language.Tag, 0, len(i18n.Languages()))
	var available []string
	if len(configured) > 0 {
		available = configured[0]
	}
	for _, locale := range i18n.Languages() {
		if !languageEnabled(locale.Code, available) {
			continue
		}
		supported = append(supported, language.MustParse(locale.Code))
	}
	if len(supported) == 0 {
		return ""
	}
	matched, _, confidence := language.NewMatcher(supported).Match(tags...)
	if confidence == language.No {
		return ""
	}
	base, _ := matched.Base()
	if languageEnabled(base.String(), available) {
		return base.String()
	}
	return ""
}

func requestLanguage(r *http.Request) string {
	if lang, ok := r.Context().Value(languageContextKey{}).(string); ok && i18n.IsSupported(lang) {
		return lang
	}
	return "en"
}
