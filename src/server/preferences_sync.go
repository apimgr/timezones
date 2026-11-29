package server

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strings"

	"github.com/apimgr/timezones/src/common/i18n"
)

const preferenceCookiePrefix = "timezones_pref_"

var preferenceKeyPattern = regexp.MustCompile(`^[a-z][a-z0-9_]{0,63}$`)
var preferenceValuePattern = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,64}$`)

type preferenceSyncData struct {
	Theme string            `json:"theme"`
	Lang  string            `json:"lang"`
	Prefs map[string]string `json:"prefs"`
	URL   string            `json:"url,omitempty"`
	Code  string            `json:"code,omitempty"`
}

type preferenceApplyData struct {
	preferenceSyncData
	Applied         []string `json:"applied"`
	Ignored         []string `json:"ignored"`
	ConsentRequired bool     `json:"consent_required,omitempty"`
	ValidCount      int      `json:"-"`
}

func (s *Server) preferenceState(r *http.Request) preferenceSyncData {
	state := preferenceSyncData{Theme: "dark", Lang: "en", Prefs: map[string]string{}}
	if cookie, err := r.Cookie("theme"); err == nil && (cookie.Value == "dark" || cookie.Value == "light" || cookie.Value == "auto") {
		state.Theme = cookie.Value
	}
	if cookie, err := r.Cookie("lang"); err == nil {
		if lang := canonicalPreferenceLanguage(cookie.Value); lang != "" {
			state.Lang = lang
		}
	} else if lang := requestLanguage(r); i18n.IsSupported(lang) {
		state.Lang = lang
	}
	for _, cookie := range r.Cookies() {
		if !strings.HasPrefix(cookie.Name, preferenceCookiePrefix) {
			continue
		}
		key := strings.TrimPrefix(cookie.Name, preferenceCookiePrefix)
		if preferenceKeyPattern.MatchString(key) && preferenceValuePattern.MatchString(cookie.Value) {
			state.Prefs[key] = cookie.Value
		}
	}
	return state
}

func (s *Server) preferenceExport(r *http.Request) preferenceSyncData {
	state := s.preferenceState(r)
	values := url.Values{"theme": {state.Theme}, "lang": {state.Lang}}
	for key, value := range state.Prefs {
		values.Set(preferenceCookiePrefix+key, value)
	}
	canonical := values.Encode()
	state.URL = s.buildURL(r, "/server/preferences/sync/import") + "?" + canonical
	state.Code = base64.RawURLEncoding.EncodeToString([]byte(canonical))
	return state
}

func (s *Server) handlePreferencesAPI(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	respondJSON(w, http.StatusOK, APIResponse{OK: true, Data: s.preferenceState(r)})
}

func (s *Server) handlePreferencesSyncAPI(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	respondJSON(w, http.StatusOK, APIResponse{OK: true, Data: s.preferenceExport(r)})
}

func (s *Server) handlePreferencesSync(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	switch r.Method {
	case http.MethodGet:
		state := s.preferenceExport(r)
		accept := strings.ToLower(r.Header.Get("Accept"))
		if strings.Contains(accept, "application/json") && !strings.Contains(accept, "text/html") {
			respondJSON(w, http.StatusOK, APIResponse{OK: true, Data: state})
			return
		}
		if strings.Contains(accept, "text/plain") {
			w.Header().Set("Content-Type", "text/plain; charset=utf-8")
			_, _ = w.Write([]byte("URL: " + state.URL + "\nCode: " + state.Code + "\n"))
			return
		}
		data, err := s.pageControls(w, r)
		if err != nil {
			s.renderPageError(w, r, http.StatusInternalServerError, "Internal Server Error", "Preferences could not be prepared.")
			return
		}
		data["Page"], data["Title"] = "preferences-sync", i18n.Translate(requestLanguage(r), "preferences.sync_title")
		data["Sync"] = state
		if err := renderTemplate(w, "base.html", data); err != nil {
			s.renderPageError(w, r, http.StatusInternalServerError, "Internal Server Error", "Preference synchronization could not be displayed.")
		}
	case http.MethodPost:
		w.Header().Set("Cache-Control", "no-store")
		if err := r.ParseForm(); err != nil {
			r.Form = make(url.Values)
		}
		if !s.csrfRequestValid(r) {
			s.renderPageError(w, r, http.StatusForbidden, "Request rejected", "The form expired or could not be validated. Reload the page and try again.")
			return
		}
		values := cloneValues(r.Form)
		delete(values, "csrf_token")
		delete(values, "redirect")
		delete(values, "code")
		input := mergePreferenceInput(values, decodePreferenceCode(r.Form.Get("code")))
		result := s.applyPreferenceInput(w, r, input)
		target := preferenceRedirectTarget(r, "/server/preferences/sync")
		_ = result
		redirectSeeOther(w, r, target)
	default:
		w.Header().Set("Allow", "GET, POST")
		s.renderPageError(w, r, http.StatusMethodNotAllowed, "Method not allowed", "Use GET or POST for this page.")
	}
}

func (s *Server) handlePreferencesSyncImport(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	input := cloneValues(r.URL.Query())
	delete(input, "code")
	input = mergePreferenceInput(input, decodePreferenceCode(r.URL.Query().Get("code")))
	result := s.applyPreferenceInput(w, r, input)
	if strings.HasPrefix(r.URL.Path, "/api/") {
		respondJSON(w, http.StatusOK, APIResponse{OK: true, Data: result})
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	redirectSeeOther(w, r, preferenceRedirectTarget(r, "/"))
}

func (s *Server) handlePreferencesSaveAPI(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	var values url.Values
	if strings.Contains(strings.ToLower(r.Header.Get("Content-Type")), "application/json") {
		var body map[string]any
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 64*1024)).Decode(&body); err != nil {
			respondError(w, http.StatusBadRequest, "Invalid JSON body")
			return
		}
		values = make(url.Values)
		for key, value := range body {
			if text, ok := value.(string); ok {
				values.Set(key, text)
			}
		}
	} else {
		_ = r.ParseForm()
		values = cloneValues(r.Form)
	}
	delete(values, "csrf_token")
	delete(values, "code")
	delete(values, "redirect")
	result := s.applyPreferenceInput(w, r, values)
	if result.ValidCount == 0 {
		w.Header().Set("Cache-Control", "no-store")
		respondJSON(w, http.StatusBadRequest, APIErrorResponse{OK: false, Error: "VALIDATION_FAILED", Message: apiLocalizedMessage(w, "errors.api_bad_request")})
		return
	}
	respondJSON(w, http.StatusOK, APIResponse{OK: true, Data: result})
}

func (s *Server) applyPreferenceInput(w http.ResponseWriter, r *http.Request, input url.Values) preferenceApplyData {
	state := s.preferenceState(r)
	result := preferenceApplyData{preferenceSyncData: state, Applied: []string{}, Ignored: []string{}}
	allowed := readConsent(r).Preferences && configBoolAt(s.config.Values, "server", "privacy", "cookies", "preferences", "enabled")
	keys := make([]string, 0, len(input))
	for key := range input {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	if len(keys) > 32 {
		keys = keys[:32]
	}
	for _, key := range keys {
		if isPreferenceControl(key) {
			continue
		}
		values := input[key]
		if len(values) == 0 || len(values[0]) > 64 {
			result.Ignored = append(result.Ignored, key)
			continue
		}
		value := values[0]
		valid := false
		cookieName := key
		canonicalValue := value
		switch key {
		case "theme":
			valid = value == "dark" || value == "light" || value == "auto"
		case "lang":
			canonical := canonicalPreferenceLanguage(value)
			valid = canonical != ""
			if valid {
				canonicalValue = canonical
			}
		default:
			if strings.HasPrefix(key, preferenceCookiePrefix) {
				prefKey := strings.TrimPrefix(key, preferenceCookiePrefix)
				valid = preferenceKeyPattern.MatchString(prefKey) && preferenceValuePattern.MatchString(value)
				cookieName = key
			}
		}
		if !valid {
			result.Ignored = append(result.Ignored, key)
			continue
		}
		result.ValidCount++
		if allowed {
			setPreferenceCookie(w, r, cookieName, canonicalValue, 31536000)
			result.Applied = append(result.Applied, key)
			switch key {
			case "theme":
				state.Theme = canonicalValue
			case "lang":
				state.Lang = canonicalValue
			default:
				if strings.HasPrefix(key, preferenceCookiePrefix) {
					state.Prefs[strings.TrimPrefix(key, preferenceCookiePrefix)] = canonicalValue
				}
			}
		}
	}
	result.ConsentRequired = result.ValidCount > 0 && !allowed
	result.preferenceSyncData = state
	return result
}

func decodePreferenceCode(code string) url.Values {
	code = strings.TrimSpace(code)
	if len(code) > 2048 {
		return make(url.Values)
	}
	if at := strings.IndexByte(code, '?'); at >= 0 {
		code = code[at+1:]
	}
	plain := strings.TrimRight(code, "=")
	if strings.Contains(plain, "=") {
		values, err := url.ParseQuery(code)
		if err == nil {
			return values
		}
		return make(url.Values)
	}
	decoded, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(code, "="))
	if err != nil {
		decoded, err = base64.URLEncoding.DecodeString(code)
	}
	if err != nil {
		return make(url.Values)
	}
	values, err := url.ParseQuery(string(decoded))
	if err != nil {
		return make(url.Values)
	}
	return values
}

func mergePreferenceInput(direct, fromCode url.Values) url.Values {
	merged := cloneValues(fromCode)
	for key, values := range direct {
		merged[key] = append([]string(nil), values...)
	}
	return merged
}

func cloneValues(values url.Values) url.Values {
	cloned := make(url.Values, len(values))
	for key, items := range values {
		cloned[key] = append([]string(nil), items...)
	}
	return cloned
}

func isPreferenceControl(key string) bool {
	switch key {
	case "csrf_token", "code", "redirect", "action", "consent_form", "consent_preferences", "consent_analytics", "ccpa_opt_out":
		return true
	default:
		return false
	}
}

func preferenceRedirectTarget(r *http.Request, fallback string) string {
	for _, target := range []string{r.FormValue("redirect"), sameOriginReferer(r)} {
		if validPreferencesRedirect(target) {
			return target
		}
	}
	return fallback
}
