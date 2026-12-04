package server

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"html/template"
	"math"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"time"
	_ "time/tzdata"

	"github.com/apimgr/timezones/src/common/i18n"
	"github.com/apimgr/timezones/src/database"
	"github.com/apimgr/timezones/src/timezones"
	"github.com/go-chi/chi/v5"
	"golang.org/x/text/language"
)

type consentState struct {
	Essential   bool  `json:"essential"`
	Preferences bool  `json:"preferences"`
	Analytics   bool  `json:"analytics"`
	Timestamp   int64 `json:"timestamp"`
}

const (
	ownerTokenCookieName = "timezones_owner_token_wxaarpwb"
	tokenViewCookieName  = "timezones_token_view"
)

type tokenPageEntry struct {
	ID, Name, Masked, Last4, Status string
	CreatedISO, CreatedUTC          string
	LastUsedISO, LastUsedUTC        string
	ExpiresISO, ExpiresUTC          string
	RevealedToken                   string
	RotateWarning, RevokeWarning    string
}

func (s *Server) setTokenViewCookie(w http.ResponseWriter, r *http.Request, value string, maxAge int) {
	if value != "" && maxAge > 0 {
		signed, err := s.signTokenViewValue(value, time.Now().UTC().Add(time.Duration(maxAge)*time.Second))
		if err != nil {
			return
		}
		value = signed
	}
	http.SetCookie(w, &http.Cookie{
		Name: tokenViewCookieName, Value: value, Path: templatePath(s.baseURL(r), "/server/preferences/tokens"), MaxAge: maxAge,
		HttpOnly: true, Secure: strings.EqualFold(schemeForRequest(r), "https"), SameSite: http.SameSiteStrictMode,
	})
}

func tokenPageTime(value *int64) (string, string) {
	if value == nil {
		return "", ""
	}
	stamp := time.Unix(*value, 0).UTC()
	return stamp.Format(time.RFC3339), stamp.Format("2006-01-02 15:04:05")
}

func tokenPageEntryFor(lang string, summary database.TokenSummary) tokenPageEntry {
	name := ""
	if summary.Name != nil {
		name = *summary.Name
	}
	status := "active"
	if summary.RevokedAt != nil {
		status = "revoked"
	} else if summary.ExpiresAt != nil && *summary.ExpiresAt <= time.Now().Unix() {
		status = "expired"
	}
	created := time.Unix(summary.CreatedAt, 0).UTC()
	entry := tokenPageEntry{
		ID: summary.ID, Name: name, Masked: "own_••••••••••••••••••••••••" + summary.Last4,
		Last4: summary.Last4, Status: status, CreatedISO: created.Format(time.RFC3339),
		CreatedUTC:    created.Format("2006-01-02 15:04:05"),
		RotateWarning: i18n.TranslateFormat(lang, "tokens.rotate_linked_warning", map[string]string{"name": name}),
		RevokeWarning: i18n.TranslateFormat(lang, "tokens.revoke_linked_warning", map[string]string{"name": name}),
	}
	entry.LastUsedISO, entry.LastUsedUTC = tokenPageTime(summary.LastUsedAt)
	entry.ExpiresISO, entry.ExpiresUTC = tokenPageTime(summary.ExpiresAt)
	return entry
}

func tokenActionTarget(path, notice, anchor string) string {
	parsed := &url.URL{Path: path}
	if notice != "" {
		query := url.Values{}
		query.Set("notice", notice)
		parsed.RawQuery = query.Encode()
	}
	parsed.Fragment = anchor
	return parsed.String()
}

func (s *Server) tokenFormCSRF(w http.ResponseWriter, r *http.Request) bool {
	if s.csrfRequestValid(r) {
		return true
	}
	s.renderPageError(w, r, http.StatusForbidden, i18n.Translate(requestLanguage(r), "errors.forbidden_title"), i18n.Translate(requestLanguage(r), "errors.csrf_failed"))
	return false
}

func (s *Server) renderTokenDBError(w http.ResponseWriter, r *http.Request, err error) {
	lang := requestLanguage(r)
	switch err {
	case database.ErrTokenNotFound, database.ErrOwnerNotFound:
		s.renderPageError(w, r, http.StatusNotFound, i18n.Translate(lang, "errors.not_found_title"), i18n.Translate(lang, "errors.not_found"))
	case database.ErrTokenLimit, database.ErrTokenNameConflict:
		s.renderPageError(w, r, http.StatusConflict, i18n.Translate(lang, "tokens.validation_title"), i18n.Translate(lang, "tokens.validation"))
	default:
		s.renderPageError(w, r, http.StatusInternalServerError, i18n.Translate(lang, "errors.internal_title"), i18n.Translate(lang, "errors.internal"))
	}
}

func (s *Server) primaryOwnerCookie(w http.ResponseWriter, r *http.Request) (database.TokenIdentity, bool) {
	if s.db == nil {
		return database.TokenIdentity{}, false
	}
	cookie, err := r.Cookie(ownerTokenCookieName)
	if err != nil || cookie.Value == "" {
		return database.TokenIdentity{}, false
	}
	hash := sha256.Sum256([]byte(cookie.Value))
	identity, err := s.db.AuthenticateToken(r.Context(), hex.EncodeToString(hash[:]))
	if err != nil || identity.Kind != "primary" {
		clearOwnerTokenCookie(w, r)
		return database.TokenIdentity{}, false
	}
	setOwnerTokenCookie(w, r, cookie.Value, tokenCookieMaxAge(s))
	return identity, true
}

func (s *Server) requirePrimaryWeb(w http.ResponseWriter, r *http.Request) (database.TokenIdentity, bool) {
	identity, ok := s.primaryOwnerCookie(w, r)
	if ok {
		return identity, true
	}
	s.renderPageError(w, r, http.StatusUnauthorized, i18n.Translate(requestLanguage(r), "tokens.unauthorized_title"), i18n.Translate(requestLanguage(r), "tokens.unauthorized"))
	return database.TokenIdentity{}, false
}

func (s *Server) handleOwnerTokensPage(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	data, err := s.pageControls(w, r)
	if err != nil {
		s.renderPageError(w, r, http.StatusInternalServerError, "Internal Server Error", "The page could not be prepared.")
		return
	}
	lang := requestLanguage(r)
	data["Page"], data["Title"] = "tokens", i18n.Translate(lang, "tokens.title")
	data["StoreAvailable"] = s.db != nil
	data["Owner"] = false
	data["ResourceLabelPlural"] = "items"
	data["NoticeText"] = ""
	if notice := r.URL.Query().Get("notice"); notice != "" {
		switch notice {
		case "created", "updated", "rotated", "revoked", "revealed":
			data["NoticeText"] = i18n.Translate(lang, "tokens.notice."+notice)
		}
	}
	data["PrimaryHelp"] = i18n.TranslateFormat(lang, "tokens.primary_help", map[string]string{"resources": "items"})
	data["ForgetWarningBody"] = i18n.TranslateFormat(lang, "tokens.forget_warning_body", map[string]string{"resources": "items"})
	identity, hasOwner := s.primaryOwnerCookie(w, r)
	if hasOwner {
		entries, listErr := s.db.ListOwnerTokens(r.Context(), identity.OwnerID)
		if listErr != nil {
			s.renderPageError(w, r, http.StatusServiceUnavailable, i18n.Translate(lang, "tokens.unavailable_title"), i18n.Translate(lang, "tokens.unavailable"))
			return
		}
		var primary *tokenPageEntry
		linked := make([]tokenPageEntry, 0, len(entries))
		for _, summary := range entries {
			entry := tokenPageEntryFor(lang, summary)
			if summary.Kind == "primary" {
				primary = &entry
			} else {
				linked = append(linked, entry)
			}
		}
		if primary == nil {
			clearOwnerTokenCookie(w, r)
			hasOwner = false
		} else {
			if viewCookie, viewErr := r.Cookie(tokenViewCookieName); viewErr == nil {
				s.setTokenViewCookie(w, r, "", -1)
				viewValue := s.verifyTokenViewValue(viewCookie.Value, time.Now().UTC())
				targetID := ""
				if viewValue == "primary" {
					targetID = identity.TokenID
				} else {
					for i := range linked {
						if linked[i].ID == viewValue {
							targetID = linked[i].ID
							break
						}
					}
				}
				if targetID != "" {
					expectedKind := "linked"
					if targetID == primary.ID {
						expectedKind = "primary"
					}
					_, encrypted, revealErr := s.db.RevealToken(r.Context(), identity.OwnerID, targetID, expectedKind, "web")
					if revealErr == nil {
						key, keyErr := encryptionKey(s.config.Values)
						if keyErr == nil {
							if raw, decryptErr := DecryptStoredToken(r.Context(), s.db, targetID, encrypted, key); decryptErr == nil {
								if targetID == primary.ID {
									primary.RevealedToken = raw
								} else {
									for i := range linked {
										if linked[i].ID == targetID {
											linked[i].RevealedToken = raw
										}
									}
								}
							}
						}
					}
				}
			}
			data["Owner"], data["Primary"], data["LinkedTokens"] = true, primary, linked
			data["LinkedCount"], data["ResourceCount"] = len(linked), 0
			data["LinkedTitle"] = i18n.TranslateFormat(lang, "tokens.linked_title", map[string]string{"count": strconv.Itoa(len(linked))})
			data["RevokePrimaryCounts"] = i18n.TranslateFormat(lang, "tokens.revoke_primary_counts", map[string]string{
				"linked_count": strconv.Itoa(len(linked)), "resource_count": "0", "resources": "items",
			})
			data["ConfirmPrimaryLast4"] = i18n.TranslateFormat(lang, "tokens.confirm_last4", map[string]string{"last4": primary.Last4})
		}
	}
	if !hasOwner {
		if viewCookie, viewErr := r.Cookie(tokenViewCookieName); viewErr == nil {
			s.setTokenViewCookie(w, r, "", -1)
			_ = viewCookie
		}
	}
	if err := renderTemplate(w, "base.html", data); err != nil {
		s.renderPageError(w, r, http.StatusInternalServerError, "Internal Server Error", "Token management could not be displayed.")
	}
}

func tokenValid(raw string) bool {
	if len(raw) != 36 || !strings.HasPrefix(raw, "own_") {
		return false
	}
	for _, value := range raw[4:] {
		if !strings.ContainsRune(tokenAlphabet, value) {
			return false
		}
	}
	return true
}

func (s *Server) handleCreatePrimaryTokenWeb(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !s.allowTokenStrict(w, r, tokenStrictKey(r, "")) || !s.tokenFormCSRF(w, r) {
		return
	}
	if s.db == nil {
		s.renderPageError(w, r, http.StatusServiceUnavailable, i18n.Translate(requestLanguage(r), "tokens.unavailable_title"), i18n.Translate(requestLanguage(r), "tokens.unavailable"))
		return
	}
	if _, ok := s.primaryOwnerCookie(w, r); ok {
		s.renderPageError(w, r, http.StatusConflict, i18n.Translate(requestLanguage(r), "tokens.already_have_title"), i18n.Translate(requestLanguage(r), "tokens.already_have"))
		return
	}
	valid, err := hasValidAPICredential(r, s)
	if err != nil {
		s.renderPageError(w, r, http.StatusServiceUnavailable, i18n.Translate(requestLanguage(r), "tokens.unavailable_title"), i18n.Translate(requestLanguage(r), "tokens.unavailable"))
		return
	}
	if valid {
		s.renderPageError(w, r, http.StatusConflict, i18n.Translate(requestLanguage(r), "tokens.already_have_title"), i18n.Translate(requestLanguage(r), "tokens.already_have"))
		return
	}
	ownerID, err := uuidV7()
	if err != nil {
		s.renderPageError(w, r, http.StatusInternalServerError, i18n.Translate(requestLanguage(r), "errors.internal_title"), i18n.Translate(requestLanguage(r), "errors.internal"))
		return
	}
	key, err := encryptionKey(s.config.Values)
	if err != nil {
		s.renderPageError(w, r, http.StatusServiceUnavailable, i18n.Translate(requestLanguage(r), "tokens.unavailable_title"), i18n.Translate(requestLanguage(r), "tokens.unavailable"))
		return
	}
	raw, issue, err := newTokenIssue(key, ownerID, "primary", nil, nil)
	if err != nil || s.db.CreateOwnerPrimary(r.Context(), issue, "web") != nil {
		s.renderPageError(w, r, http.StatusInternalServerError, i18n.Translate(requestLanguage(r), "errors.internal_title"), i18n.Translate(requestLanguage(r), "errors.internal"))
		return
	}
	setOwnerTokenCookie(w, r, raw, tokenCookieMaxAge(s))
	s.setTokenViewCookie(w, r, "primary", 60)
	redirectSeeOther(w, r, tokenActionTarget("/server/preferences/tokens", "created", "primary"))
}

func (s *Server) handleRestorePrimaryTokenWeb(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !s.allowTokenStrict(w, r, tokenStrictKey(r, "")) || !s.tokenFormCSRF(w, r) {
		return
	}
	if s.db == nil {
		s.renderPageError(w, r, http.StatusServiceUnavailable, i18n.Translate(requestLanguage(r), "tokens.unavailable_title"), i18n.Translate(requestLanguage(r), "tokens.unavailable"))
		return
	}
	raw := strings.TrimSpace(r.Form.Get("token"))
	if !tokenValid(raw) {
		s.renderPageError(w, r, http.StatusBadRequest, i18n.Translate(requestLanguage(r), "tokens.restore_failed_title"), i18n.Translate(requestLanguage(r), "tokens.restore_failed"))
		return
	}
	hash := sha256.Sum256([]byte(raw))
	if _, err := s.db.RestorePrimaryToken(r.Context(), hex.EncodeToString(hash[:]), "web"); err != nil {
		clearOwnerTokenCookie(w, r)
		s.renderPageError(w, r, http.StatusBadRequest, i18n.Translate(requestLanguage(r), "tokens.restore_failed_title"), i18n.Translate(requestLanguage(r), "tokens.restore_failed"))
		return
	}
	setOwnerTokenCookie(w, r, raw, tokenCookieMaxAge(s))
	redirectSeeOther(w, r, "/server/preferences/tokens#primary")
}

func (s *Server) handleRevealPrimaryTokenWeb(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	identity, ok := s.primaryOwnerCookie(w, r)
	if ok && !s.allowTokenStrict(w, r, tokenStrictKey(r, identity.OwnerID)) {
		return
	}
	if !ok {
		if !s.allowTokenStrict(w, r, tokenStrictKey(r, "")) {
			return
		}
		s.requirePrimaryWeb(w, r)
		return
	}
	if !s.tokenFormCSRF(w, r) {
		return
	}
	s.setTokenViewCookie(w, r, "primary", 60)
	redirectSeeOther(w, r, "/server/preferences/tokens#primary")
}

func (s *Server) handleRotatePrimaryTokenWeb(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	identity, ok := s.primaryOwnerCookie(w, r)
	if ok && !s.allowTokenStrict(w, r, tokenStrictKey(r, identity.OwnerID)) {
		return
	}
	if !ok {
		if !s.allowTokenStrict(w, r, tokenStrictKey(r, "")) {
			return
		}
		s.requirePrimaryWeb(w, r)
		return
	}
	if !s.tokenFormCSRF(w, r) {
		return
	}
	key, err := encryptionKey(s.config.Values)
	if err != nil {
		s.renderPageError(w, r, http.StatusServiceUnavailable, "", "")
		return
	}
	raw, issue, err := newTokenIssue(key, identity.OwnerID, "primary", nil, nil)
	if err != nil {
		s.renderPageError(w, r, http.StatusInternalServerError, "", "")
		return
	}
	issue.ID = identity.TokenID
	if err = s.db.RotateToken(r.Context(), identity.OwnerID, identity.TokenID, issue, identity.Hash, "web"); err != nil {
		s.renderTokenDBError(w, r, err)
		return
	}
	setOwnerTokenCookie(w, r, raw, tokenCookieMaxAge(s))
	s.setTokenViewCookie(w, r, "primary", 60)
	redirectSeeOther(w, r, tokenActionTarget("/server/preferences/tokens", "rotated", "primary"))
}

func (s *Server) handleRevokePrimaryTokenWeb(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	identity, ok := s.primaryOwnerCookie(w, r)
	if ok && !s.allowTokenStrict(w, r, tokenStrictKey(r, identity.OwnerID)) {
		return
	}
	if !ok {
		if !s.allowTokenStrict(w, r, tokenStrictKey(r, "")) {
			return
		}
		s.requirePrimaryWeb(w, r)
		return
	}
	if !s.tokenFormCSRF(w, r) {
		return
	}
	entries, err := s.db.ListOwnerTokens(r.Context(), identity.OwnerID)
	if err != nil {
		s.renderPageError(w, r, http.StatusServiceUnavailable, "", "")
		return
	}
	var last4 string
	for _, entry := range entries {
		if entry.Kind == "primary" {
			last4 = entry.Last4
			break
		}
	}
	confirm := r.Form.Get("confirm")
	if len(last4) != 4 || len(confirm) != 4 || subtle.ConstantTimeCompare([]byte(last4), []byte(confirm)) != 1 {
		s.renderPageError(w, r, http.StatusBadRequest, i18n.Translate(requestLanguage(r), "tokens.revoke_confirm_failed_title"), i18n.Translate(requestLanguage(r), "tokens.revoke_confirm_failed"))
		return
	}
	if _, _, err = s.db.RevokeOwner(r.Context(), identity.OwnerID, "web", nil); err != nil {
		s.renderTokenDBError(w, r, err)
		return
	}
	if err := s.renewCSRFToken(w, r); err != nil {
		s.renderPageError(w, r, http.StatusInternalServerError, i18n.Translate(requestLanguage(r), "errors.internal_title"), i18n.Translate(requestLanguage(r), "errors.internal"))
		return
	}
	clearOwnerTokenCookie(w, r)
	s.setTokenViewCookie(w, r, "", -1)
	w.Header().Set("Clear-Site-Data", `"storage"`)
	redirectSeeOther(w, r, "/server/preferences/tokens")
}

func (s *Server) handleForgetOwnerTokenWeb(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !s.tokenFormCSRF(w, r) {
		return
	}
	clearOwnerTokenCookie(w, r)
	s.setTokenViewCookie(w, r, "", -1)
	w.Header().Set("Clear-Site-Data", `"storage"`)
	redirectSeeOther(w, r, "/server/preferences/tokens")
}

func (s *Server) handleCreateLinkedTokenWeb(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	identity, ok := s.primaryOwnerCookie(w, r)
	if !ok {
		s.requirePrimaryWeb(w, r)
		return
	}
	if !s.allowTokenStrict(w, r, tokenStrictKey(r, identity.OwnerID)) {
		return
	}
	if !s.tokenFormCSRF(w, r) {
		return
	}
	name := strings.TrimSpace(r.Form.Get("name"))
	if n := len([]rune(name)); n < 1 || n > 64 {
		s.renderPageError(w, r, http.StatusBadRequest, i18n.Translate(requestLanguage(r), "tokens.validation_title"), i18n.Translate(requestLanguage(r), "tokens.validation"))
		return
	}
	expires, expiresOn := r.Form.Get("expires"), r.Form.Get("expires_on")
	var expiry *int64
	if expires == "custom" {
		value, err := parseTokenExpiry(nil, &expiresOn)
		if err != nil {
			s.renderPageError(w, r, http.StatusBadRequest, i18n.Translate(requestLanguage(r), "tokens.validation_title"), i18n.Translate(requestLanguage(r), "tokens.validation"))
			return
		}
		expiry = value
	} else {
		if expiresOn != "" {
			s.renderPageError(w, r, http.StatusBadRequest, i18n.Translate(requestLanguage(r), "tokens.validation_title"), i18n.Translate(requestLanguage(r), "tokens.validation"))
			return
		}
		value, err := parseTokenExpiry(&expires, nil)
		if err != nil {
			s.renderPageError(w, r, http.StatusBadRequest, i18n.Translate(requestLanguage(r), "tokens.validation_title"), i18n.Translate(requestLanguage(r), "tokens.validation"))
			return
		}
		expiry = value
	}
	key, err := encryptionKey(s.config.Values)
	if err != nil {
		s.renderPageError(w, r, http.StatusServiceUnavailable, "", "")
		return
	}
	_, issue, err := newTokenIssue(key, identity.OwnerID, "linked", &name, expiry)
	if err != nil {
		s.renderPageError(w, r, http.StatusInternalServerError, "", "")
		return
	}
	if err = s.db.CreateLinkedToken(r.Context(), issue, tokenMaxLinked(s), "web"); err != nil {
		s.renderTokenDBError(w, r, err)
		return
	}
	s.setTokenViewCookie(w, r, issue.ID, 60)
	redirectSeeOther(w, r, tokenActionTarget("/server/preferences/tokens", "created", "token-"+issue.ID))
}

func (s *Server) linkedOwnerAction(w http.ResponseWriter, r *http.Request, strict bool) (database.TokenIdentity, bool) {
	identity, ok := s.primaryOwnerCookie(w, r)
	if ok && strict && !s.allowTokenStrict(w, r, tokenStrictKey(r, identity.OwnerID)) {
		return database.TokenIdentity{}, false
	}
	if !ok {
		if strict && !s.allowTokenStrict(w, r, tokenStrictKey(r, "")) {
			return database.TokenIdentity{}, false
		}
		s.requirePrimaryWeb(w, r)
		return database.TokenIdentity{}, false
	}
	if !s.tokenFormCSRF(w, r) {
		return database.TokenIdentity{}, false
	}
	return identity, true
}

func (s *Server) linkedTokenByID(ctxOwner string, tokens []database.TokenSummary, id string) (database.TokenSummary, bool) {
	for _, token := range tokens {
		if token.ID == id && token.Kind == "linked" && token.RevokedAt == nil {
			return token, true
		}
	}
	return database.TokenSummary{}, false
}

func (s *Server) handleRevealLinkedTokenWeb(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	identity, ok := s.linkedOwnerAction(w, r, true)
	if !ok {
		return
	}
	id := chi.URLParam(r, "id")
	entries, err := s.db.ListOwnerTokens(r.Context(), identity.OwnerID)
	if err != nil {
		s.renderPageError(w, r, http.StatusServiceUnavailable, "", "")
		return
	}
	if _, found := s.linkedTokenByID(identity.OwnerID, entries, id); !found {
		s.renderPageError(w, r, http.StatusNotFound, i18n.Translate(requestLanguage(r), "errors.not_found_title"), i18n.Translate(requestLanguage(r), "errors.not_found"))
		return
	}
	s.setTokenViewCookie(w, r, id, 60)
	redirectSeeOther(w, r, tokenActionTarget("/server/preferences/tokens", "revealed", "token-"+id))
}

func (s *Server) handleRotateLinkedTokenWeb(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	identity, ok := s.linkedOwnerAction(w, r, true)
	if !ok {
		return
	}
	id := chi.URLParam(r, "id")
	entries, err := s.db.ListOwnerTokens(r.Context(), identity.OwnerID)
	if err != nil {
		s.renderPageError(w, r, http.StatusServiceUnavailable, "", "")
		return
	}
	current, found := s.linkedTokenByID(identity.OwnerID, entries, id)
	if !found {
		s.renderPageError(w, r, http.StatusNotFound, i18n.Translate(requestLanguage(r), "errors.not_found_title"), i18n.Translate(requestLanguage(r), "errors.not_found"))
		return
	}
	key, err := encryptionKey(s.config.Values)
	if err != nil {
		s.renderPageError(w, r, http.StatusServiceUnavailable, "", "")
		return
	}
	raw, issue, err := newTokenIssue(key, identity.OwnerID, "linked", current.Name, current.ExpiresAt)
	if err != nil {
		s.renderPageError(w, r, http.StatusInternalServerError, "", "")
		return
	}
	issue.ID = id
	expectedHash, err := s.db.TokenHash(r.Context(), identity.OwnerID, id)
	if err != nil {
		s.renderTokenDBError(w, r, err)
		return
	}
	if err = s.db.RotateToken(r.Context(), identity.OwnerID, id, issue, expectedHash, "web"); err != nil {
		s.renderTokenDBError(w, r, err)
		return
	}
	s.setTokenViewCookie(w, r, id, 60)
	redirectSeeOther(w, r, tokenActionTarget("/server/preferences/tokens", "rotated", "token-"+id))
	_ = raw
}

func (s *Server) handleUpdateLinkedTokenWeb(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	identity, ok := s.linkedOwnerAction(w, r, true)
	if !ok {
		return
	}
	id := chi.URLParam(r, "id")
	name := strings.TrimSpace(r.Form.Get("name"))
	if n := len([]rune(name)); n < 1 || n > 64 {
		s.renderPageError(w, r, http.StatusBadRequest, i18n.Translate(requestLanguage(r), "tokens.validation_title"), i18n.Translate(requestLanguage(r), "tokens.validation"))
		return
	}
	var expiry **int64
	expires, expiresOn := r.Form.Get("expires"), r.Form.Get("expires_on")
	if expires == "custom" {
		value, err := parseTokenExpiry(nil, &expiresOn)
		if err != nil {
			s.renderPageError(w, r, http.StatusBadRequest, i18n.Translate(requestLanguage(r), "tokens.validation_title"), i18n.Translate(requestLanguage(r), "tokens.validation"))
			return
		}
		expiry = &value
	} else if expires != "" {
		if expiresOn != "" {
			s.renderPageError(w, r, http.StatusBadRequest, i18n.Translate(requestLanguage(r), "tokens.validation_title"), i18n.Translate(requestLanguage(r), "tokens.validation"))
			return
		}
		value, err := parseTokenExpiry(&expires, nil)
		if err != nil {
			s.renderPageError(w, r, http.StatusBadRequest, i18n.Translate(requestLanguage(r), "tokens.validation_title"), i18n.Translate(requestLanguage(r), "tokens.validation"))
			return
		}
		expiry = &value
	} else if expiresOn != "" {
		s.renderPageError(w, r, http.StatusBadRequest, i18n.Translate(requestLanguage(r), "tokens.validation_title"), i18n.Translate(requestLanguage(r), "tokens.validation"))
		return
	}
	if err := s.db.UpdateLinkedToken(r.Context(), identity.OwnerID, id, &name, expiry); err != nil {
		s.renderTokenDBError(w, r, err)
		return
	}
	redirectSeeOther(w, r, tokenActionTarget("/server/preferences/tokens", "updated", "token-"+id))
}

func (s *Server) handleRevokeLinkedTokenWeb(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	identity, ok := s.linkedOwnerAction(w, r, true)
	if !ok {
		return
	}
	id := chi.URLParam(r, "id")
	if err := s.db.RevokeLinkedToken(r.Context(), identity.OwnerID, id, "owner_action", "web"); err != nil {
		s.renderTokenDBError(w, r, err)
		return
	}
	if err := s.renewCSRFToken(w, r); err != nil {
		s.renderPageError(w, r, http.StatusInternalServerError, i18n.Translate(requestLanguage(r), "errors.internal_title"), i18n.Translate(requestLanguage(r), "errors.internal"))
		return
	}
	redirectSeeOther(w, r, tokenActionTarget("/server/preferences/tokens", "revoked", "linked-tokens-heading"))
}

func configIntAt(values map[string]any, path ...string) int {
	var current any = values
	for _, key := range path {
		object, ok := current.(map[string]any)
		if !ok {
			return 0
		}
		current = object[key]
	}
	switch value := current.(type) {
	case int:
		return value
	case int64:
		return int(value)
	case float64:
		return int(value)
	case json.Number:
		parsed, _ := value.Int64()
		return int(parsed)
	case string:
		parsed, _ := strconv.Atoi(strings.TrimSpace(value))
		return parsed
	default:
		return 0
	}
}

func (s *Server) allowTokenStrict(w http.ResponseWriter, r *http.Request, key string) bool {
	requests := configIntAt(s.currentConfig().Values, "server", "rate_limit", "strict", "requests")
	windowSeconds := configIntAt(s.currentConfig().Values, "server", "rate_limit", "strict", "window")
	if requests <= 0 {
		requests = 10
	}
	if windowSeconds <= 0 {
		windowSeconds = 900
	}
	if key == "" {
		key = "ip:" + rateLimitClientAddress(r.RemoteAddr)
	}
	window := time.Duration(windowSeconds) * time.Second
	allowed, retry := s.consumeRateLimit("strict:"+key, requests, window)
	if !allowed {
		writeRateLimitError(w, retry)
	}
	return allowed
}

func readConsent(r *http.Request) consentState {
	state, valid := readConsentState(r)
	if !valid {
		return consentState{Essential: true}
	}
	return state
}

func readConsentState(r *http.Request) (consentState, bool) {
	cookie, err := r.Cookie("cookie_consent")
	if err != nil {
		return consentState{Essential: true}, false
	}
	decoded, err := url.PathUnescape(cookie.Value)
	if err != nil {
		return consentState{Essential: true}, false
	}
	var state consentState
	if err := json.Unmarshal([]byte(decoded), &state); err != nil {
		return consentState{Essential: true}, false
	}
	if !state.Essential || state.Timestamp <= 0 {
		return consentState{Essential: true}, false
	}
	state.Essential = true
	return state, true
}

func setPreferenceCookie(w http.ResponseWriter, r *http.Request, name, value string, maxAge int) {
	secure := strings.HasPrefix(schemeForRequest(r), "https")
	http.SetCookie(w, &http.Cookie{
		Name: name, Value: value, Path: "/", MaxAge: maxAge,
		SameSite: http.SameSiteLaxMode, Secure: secure,
	})
}

func schemeForRequest(r *http.Request) string {
	if r.TLS != nil {
		return "https"
	}
	if trustedProxy, _ := r.Context().Value(trustedProxyContextKey{}).(bool); trustedProxy {
		if strings.EqualFold(firstHeaderValue(r.Header.Get("X-Forwarded-Proto")), "https") ||
			strings.EqualFold(firstHeaderValue(r.Header.Get("X-Forwarded-Ssl")), "on") ||
			strings.EqualFold(firstHeaderValue(r.Header.Get("X-Url-Scheme")), "https") {
			return "https"
		}
	}
	return "http"
}

func secureRedirectTarget(r *http.Request) string {
	if target := r.FormValue("redirect"); validPreferencesRedirect(target) {
		return target
	}
	if target := sameOriginReferer(r); target != "" {
		return target
	}
	return "/"
}

func sameOriginReferer(r *http.Request) string {
	if parsed, err := url.Parse(r.Referer()); err == nil && parsed.Host != "" {
		requestURL, requestErr := url.Parse(schemeForRequest(r) + "://" + r.Host)
		if requestErr == nil && strings.EqualFold(parsed.Host, requestURL.Host) && parsed.Scheme == requestURL.Scheme && validPreferencesRedirect(parsed.RequestURI()) {
			return parsed.RequestURI()
		}
	}
	return ""
}

func validPreferencesRedirect(target string) bool {
	if target == "" || !strings.HasPrefix(target, "/") || strings.HasPrefix(target, "//") || strings.HasPrefix(target, "/\\") || strings.ContainsAny(target, "\r\n") {
		return false
	}
	parsed, err := url.Parse(target)
	return err == nil && !parsed.IsAbs() && parsed.Host == "" && parsed.Path != "" &&
		!strings.HasPrefix(parsed.Path, "//") && !strings.HasPrefix(parsed.Path, "/\\") && !strings.ContainsAny(parsed.Path, "\r\n") &&
		parsed.Path != "/server/preferences" && !strings.HasPrefix(parsed.Path, "/server/preferences/")
}

func configBoolAt(values map[string]any, path ...string) bool {
	var current any = values
	for _, key := range path {
		object, ok := current.(map[string]any)
		if !ok {
			return false
		}
		current = object[key]
	}
	value, _ := current.(bool)
	return value
}

func configStringAt(values map[string]any, path ...string) string {
	var current any = values
	for _, key := range path {
		object, ok := current.(map[string]any)
		if !ok {
			return ""
		}
		current = object[key]
	}
	value, _ := current.(string)
	return strings.TrimSpace(value)
}

func canonicalPreferenceLanguage(value string) string {
	value = strings.TrimSpace(value)
	if value == "" || len(value) > 64 {
		return ""
	}
	if i18n.IsSupported(strings.ToLower(value)) {
		return strings.ToLower(value)
	}
	tag, err := language.Parse(value)
	if err != nil {
		return ""
	}
	base, _ := tag.Base()
	code := strings.ToLower(base.String())
	if i18n.IsSupported(code) {
		return code
	}
	return ""
}

func redirectSeeOther(w http.ResponseWriter, r *http.Request, target string) {
	w.Header().Set("Location", target)
	w.WriteHeader(http.StatusSeeOther)
}

func (s *Server) handlePreferencesPage(w http.ResponseWriter, r *http.Request) {
	data, err := s.pageControls(w, r)
	if err != nil {
		s.renderPageError(w, r, http.StatusInternalServerError, "Internal Server Error", "The page could not be prepared.")
		return
	}
	state := readConsent(r)
	langCookie, hasLanguage := r.Cookie("lang")
	selectedLanguage := ""
	if readConsent(r).Preferences && hasLanguage == nil && s.languageAvailable(langCookie.Value) {
		selectedLanguage = strings.ToLower(langCookie.Value)
	}
	data["Page"], data["Title"] = "preferences", i18n.Translate(requestLanguage(r), "preferences.title")
	data["PreferencePages"] = s.registeredPages("preferences", requestLanguage(r))
	data["Languages"], data["SelectedLanguage"] = s.enabledLanguages(), selectedLanguage
	data["ThemeOptions"] = []string{"dark", "light", "auto"}
	data["CancelURL"] = sameOriginReferer(r)
	if data["CancelURL"] == "" {
		data["CancelURL"] = "/"
	}
	data["ConsentPreferences"], data["ConsentAnalytics"] = state.Preferences, state.Analytics
	data["ShowCCPA"] = configBoolAt(s.config.Values, "server", "privacy", "data", "sold")
	if data["ShowCCPA"].(bool) {
		if cookie, err := r.Cookie("ccpa_opt_out"); err == nil && cookie.Value == "true" {
			data["CCPAOptOut"] = true
		}
	}
	data["PreferenceCookieEnabled"] = configBoolAt(s.config.Values, "server", "privacy", "cookies", "preferences", "enabled")
	data["AnalyticsCookieEnabled"] = configBoolAt(s.config.Values, "server", "privacy", "cookies", "analytics", "enabled")
	if err := renderTemplate(w, "base.html", data); err != nil {
		s.renderPageError(w, r, http.StatusInternalServerError, "Internal Server Error", "Preferences could not be displayed.")
	}
}

func (s *Server) handlePreferencesSave(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	_ = r.ParseForm()
	if !s.csrfRequestValid(r) {
		s.renderPageError(w, r, http.StatusForbidden, "Request rejected", "The form expired or could not be validated. Reload the page and try again.")
		return
	}
	redirect := secureRedirectTarget(r)
	if r.Form.Get("action") == "reset" {
		deleted := map[string]bool{}
		for _, name := range []string{"theme", "lang", "cookie_consent", "ccpa_opt_out", "timezones_build"} {
			setPreferenceCookie(w, r, name, "", -1)
			deleted[name] = true
		}
		for _, cookie := range r.Cookies() {
			if strings.HasPrefix(cookie.Name, "timezones_pref_") && !deleted[cookie.Name] {
				setPreferenceCookie(w, r, cookie.Name, "", -1)
			}
		}
		w.Header().Set("Clear-Site-Data", `"storage"`)
		redirectSeeOther(w, r, "/")
		return
	}

	preferencesAllowed := readConsent(r).Preferences
	if r.Form.Get("consent_form") == "1" {
		previous := readConsent(r)
		state := consentState{
			Essential:   true,
			Preferences: r.Form.Get("consent_preferences") == "on" && configBoolAt(s.config.Values, "server", "privacy", "cookies", "preferences", "enabled"),
			Analytics:   r.Form.Get("consent_analytics") == "on" && configBoolAt(s.config.Values, "server", "privacy", "cookies", "analytics", "enabled"),
			Timestamp:   time.Now().Unix(),
		}
		encoded, marshalErr := json.Marshal(state)
		if marshalErr != nil {
			s.renderPageError(w, r, http.StatusInternalServerError, "Internal Server Error", "Your preferences could not be saved.")
			return
		}
		if err := s.auditConsentChanges(r, previous, state, "preferences_form"); err != nil {
			s.renderPageError(w, r, http.StatusServiceUnavailable, "Preferences could not be saved", "Your consent choice could not be recorded. Try again later.")
			return
		}
		setPreferenceCookie(w, r, "cookie_consent", url.PathEscape(string(encoded)), 31536000)
		preferencesAllowed = state.Preferences
		if configBoolAt(s.config.Values, "server", "privacy", "data", "sold") {
			if r.Form.Get("ccpa_opt_out") == "on" {
				setPreferenceCookie(w, r, "ccpa_opt_out", "true", 31536000)
			} else {
				setPreferenceCookie(w, r, "ccpa_opt_out", "", -1)
			}
		}
	}
	if preferencesAllowed {
		theme := r.Form.Get("theme")
		if theme == "dark" || theme == "light" || theme == "auto" {
			setPreferenceCookie(w, r, "theme", theme, 31536000)
		}
		lang := r.Form.Get("lang")
		if lang == "auto" {
			setPreferenceCookie(w, r, "lang", "", -1)
		} else if canonical := canonicalPreferenceLanguage(lang); s.languageAvailable(canonical) {
			setPreferenceCookie(w, r, "lang", canonical, 31536000)
		}
	} else if r.Form.Get("theme") != "" || r.Form.Get("lang") != "" {
		parsed, err := url.Parse(redirect)
		if err == nil {
			query := parsed.Query()
			query.Set("consent_required", "1")
			parsed.RawQuery = query.Encode()
			redirect = parsed.RequestURI()
		}
	}
	redirectSeeOther(w, r, redirect)
}

func (s *Server) handleConsent(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	_ = r.ParseForm()
	if !s.csrfRequestValid(r) {
		s.renderPageError(w, r, http.StatusForbidden, "Request rejected", "The form expired or could not be validated. Reload the page and try again.")
		return
	}
	choice := r.Form.Get("choice")
	if choice != "accept" && choice != "decline" && choice != "save" {
		redirectSeeOther(w, r, secureRedirectTarget(r))
		return
	}
	previous := readConsent(r)
	preferences := choice == "accept"
	analytics := choice == "accept"
	if choice == "save" {
		preferences = r.Form.Get("consent_preferences") == "on"
		analytics = r.Form.Get("consent_analytics") == "on"
	}
	state := consentState{
		Essential:   true,
		Preferences: preferences && configBoolAt(s.config.Values, "server", "privacy", "cookies", "preferences", "enabled"),
		Analytics:   analytics && configBoolAt(s.config.Values, "server", "privacy", "cookies", "analytics", "enabled"),
		Timestamp:   time.Now().Unix(),
	}
	encoded, err := json.Marshal(state)
	if err != nil {
		s.renderPageError(w, r, http.StatusInternalServerError, "Internal Server Error", "Your cookie choice could not be saved.")
		return
	}
	if err := s.auditConsentChanges(r, previous, state, "consent_form"); err != nil {
		s.renderPageError(w, r, http.StatusServiceUnavailable, "Consent could not be saved", "Your consent choice could not be recorded. Try again later.")
		return
	}
	setPreferenceCookie(w, r, "cookie_consent", url.PathEscape(string(encoded)), 31536000)
	redirectSeeOther(w, r, secureRedirectTarget(r))
}

func (s *Server) auditConsentChanges(r *http.Request, previous, next consentState, source string) error {
	if s == nil || r == nil {
		return fmt.Errorf("consent audit is unavailable")
	}
	actorID := ""
	if cookie, err := r.Cookie(ownerTokenCookieName); err == nil && s.db != nil {
		tokenHash := sha256.Sum256([]byte(cookie.Value))
		identity, lookupErr := s.db.CheckToken(r.Context(), hex.EncodeToString(tokenHash[:]))
		if lookupErr == nil && identity.Kind == "primary" {
			actorID = identity.OwnerID
		}
	}
	actorIP := consentAuditClientIP(r)
	_, previousWasExplicit := readConsentState(r)
	policyVersion := configStringAt(s.currentConfig().Values, "server", "privacy", "consent", "policy", "version")
	values := []struct {
		name string
		old  bool
		new  bool
	}{
		{name: "preferences", old: previous.Preferences, new: next.Preferences},
		{name: "analytics", old: previous.Analytics, new: next.Analytics},
	}
	for _, value := range values {
		if value.old == value.new && previousWasExplicit {
			continue
		}
		details := map[string]string{
			"consent_type":   value.name,
			"new_value":      strconv.FormatBool(value.new),
			"policy_version": policyVersion,
			"source":         source,
		}
		if err := RecordSecurityAuditFileEvent(r.Context(), s.db, s.logsDir, s.currentConfig(), "compliance.consent_updated", actorID, actorIP, "cookie_consent", value.name, details); err != nil {
			return err
		}
	}
	return nil
}

func consentAuditClientIP(r *http.Request) string {
	address := strings.TrimSpace(r.RemoteAddr)
	if address == "tor" || strings.HasPrefix(address, "tor:") {
		return address
	}
	if parsed, valid := normalizeProxyAddress(address); valid {
		return parsed.String()
	}
	return ""
}

type pageInfo struct {
	Title       string
	Description string
	Body        string
}

func (s *Server) renderPageError(w http.ResponseWriter, r *http.Request, status int, title, message string) {
	data, err := s.pageControls(w, r)
	if err != nil {
		data = map[string]interface{}{"Theme": "dark", "NextTheme": "light", "Lang": "en", "Direction": "ltr"}
	}
	lang := requestLanguage(r)
	messageKey := map[int]string{
		http.StatusBadRequest:          "errors.api_bad_request",
		http.StatusUnauthorized:        "errors.api_unauthorized",
		http.StatusForbidden:           "errors.forbidden",
		http.StatusNotFound:            "errors.not_found",
		http.StatusMethodNotAllowed:    "errors.api_method_not_allowed",
		http.StatusConflict:            "errors.api_conflict",
		http.StatusInternalServerError: "errors.internal",
		http.StatusBadGateway:          "errors.api_server_error",
		http.StatusServiceUnavailable:  "errors.api_unavailable",
	}[status]
	if messageKey != "" {
		if strings.TrimSpace(message) == "" {
			message = i18n.Translate(lang, messageKey)
		}
		if strings.TrimSpace(title) == "" {
			title = i18n.Translate(lang, "common.error")
		}
	}
	if status == http.StatusNotFound {
		title = i18n.Translate(lang, "errors.not_found_title")
	}
	data["Page"], data["Title"], data["ErrorCode"], data["ErrorMessage"] = "error", title, status, message
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	rendered := httptest.NewRecorder()
	if err := renderTemplate(rendered, "base.html", data); err != nil {
		renderFallbackError(w, r, status)
		return
	}
	for key, values := range rendered.Header() {
		if strings.EqualFold(key, "Cache-Control") || strings.EqualFold(key, "Content-Type") {
			continue
		}
		w.Header()[key] = append([]string(nil), values...)
	}
	w.WriteHeader(status)
	_, _ = w.Write(rendered.Body.Bytes())
}

func renderFallbackError(w http.ResponseWriter, r *http.Request, status int) {
	message := http.StatusText(status)
	if strings.Contains(r.Header.Get("Accept"), "application/json") {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(APIErrorResponse{OK: false, Error: "SERVER_ERROR", Message: message})
		return
	}
	if strings.Contains(r.Header.Get("Accept"), "text/plain") {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(status)
		_, _ = fmt.Fprintf(w, "%s\nHome: /\n", message)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	_, _ = fmt.Fprintf(w, "<!doctype html><html lang=\"en\"><head><meta charset=\"utf-8\"><meta name=\"viewport\" content=\"width=device-width, initial-scale=1\"><title>%d %s</title></head><body><main><h1>%d %s</h1><p><a href=\"/\">Home</a></p></main></body></html>", status, message, status, message)
}

func (s *Server) renderInfoPage(w http.ResponseWriter, r *http.Request, page, title, description, body string) {
	data, err := s.pageControls(w, r)
	if err != nil {
		s.renderPageError(w, r, http.StatusInternalServerError, "Internal Server Error", "The page could not be prepared.")
		return
	}
	lang := requestLanguage(r)
	if translated := i18n.Translate(lang, page+".title"); translated != page+".title" {
		title = translated
	}
	if translated := i18n.Translate(lang, page+".description"); translated != page+".description" {
		description = translated
	}
	if translated := i18n.Translate(lang, page+".body"); translated != page+".body" {
		body = translated
	}
	data["Page"], data["Title"] = page, title
	if page == "about" || page == "help" || page == "terms" {
		allowOfflinePage(data, r)
	}
	data["Description"], data["Body"], data["Version"] = description, body, s.version
	data["BuildDate"] = formatOperatorBuildDate(s.buildDate)
	data["APIPrefix"] = s.apiPrefix()
	data["SearchURL"] = s.buildURL(r, s.apiPrefix()+"/timezones/search?q=America%2FNew_York")
	data["ListURL"] = s.buildURL(r, s.apiPrefix()+"/timezones")
	data["CurrentTimeURL"] = s.buildURL(r, s.apiPrefix()+"/timezones/current/America/New_York")
	data["OpenAPIPageURL"] = s.buildURL(r, "/server/docs/swagger")
	data["GraphQLPageURL"] = s.buildURL(r, "/server/docs/graphql")
	data["GraphQLURL"] = s.buildURL(r, s.apiPrefix()+"/server/graphql")
	data["MCPHelpURL"] = s.buildURL(r, "/server/help/mcp")
	if page == "help" {
		data["HelpPages"] = s.registeredPages("help", lang)
	}
	if err := renderTemplate(w, "base.html", data); err != nil {
		s.renderPageError(w, r, http.StatusInternalServerError, "Internal Server Error", "The page could not be displayed.")
	}
}

func allowOfflinePage(data map[string]interface{}, r *http.Request) {
	if r.Method != http.MethodGet || data["Page"] == "privacy" {
		return
	}
	for _, cookie := range r.Cookies() {
		if strings.Contains(cookie.Name, "_owner_token_") || cookie.Name == ownerTokenCookieName || cookie.Name == tokenViewCookieName ||
			cookie.Name == "session" || cookie.Name == "session_id" || strings.HasPrefix(cookie.Name, "timezones_pref_") {
			return
		}
	}
	data["PublicOffline"] = true
	theme, _ := data["Theme"].(string)
	lang, _ := data["Lang"].(string)
	consent, valid := readConsentState(r)
	consentValues := "unset"
	if valid {
		consentValues = fmt.Sprintf("set:%t:%t:%t", consent.Essential, consent.Preferences, consent.Analytics)
	}
	consentHash := sha256.Sum256([]byte(consentValues))
	data["OfflineVariant"] = theme + "." + lang + "." + hex.EncodeToString(consentHash[:4])
}

func (s *Server) pageControls(w http.ResponseWriter, r *http.Request) (map[string]interface{}, error) {
	return s.pageControlsMode(w, r, true)
}

func (s *Server) pageControlsReadOnly(w http.ResponseWriter, r *http.Request) (map[string]interface{}, error) {
	return s.pageControlsMode(w, r, false)
}

func (s *Server) pageControlsMode(w http.ResponseWriter, r *http.Request, includeCSRF bool) (map[string]interface{}, error) {
	lang := requestLanguage(r)
	baseURL := s.baseURL(r)
	direction := "ltr"
	languageName := "English"
	if locale, ok := i18n.Language(lang); ok {
		direction, languageName = locale.Direction, locale.NativeName
	}
	theme := "dark"
	if readConsent(r).Preferences {
		if cookie, err := r.Cookie("theme"); err == nil && (cookie.Value == "light" || cookie.Value == "dark" || cookie.Value == "auto") {
			theme = cookie.Value
		}
	}
	csrfToken := ""
	if includeCSRF {
		var err error
		csrfToken, err = s.ensureCSRFToken(w, r)
		if err != nil {
			return nil, err
		}
	}
	themeName := i18n.Translate(lang, "theme."+theme)
	message := configStringAt(s.config.Values, "server", "privacy", "consent", "message")
	messageKey := "privacy.consent_message"
	if configBoolAt(s.config.Values, "server", "privacy", "data", "sold") {
		message = configStringAt(s.config.Values, "server", "privacy", "consent", "message_if_sold")
		messageKey = "privacy.consent_message_if_sold"
	}
	if message == "" || strings.HasPrefix(message, "In accordance with the EU GDPR") {
		message = i18n.Translate(lang, messageKey)
	}
	policyURL := configStringAt(s.config.Values, "server", "privacy", "consent", "policy", "url")
	if policyURL == "" {
		policyURL = "/server/privacy"
	}
	policyURL = templatePath(baseURL, policyURL)
	policyText := configStringAt(s.config.Values, "server", "privacy", "consent", "policy", "text")
	if policyText == "" || policyText == "Privacy Policy" {
		policyText = i18n.Translate(lang, "privacy.policy_text")
	}
	declineText := configStringAt(s.config.Values, "server", "privacy", "consent", "buttons", "decline")
	if declineText == "" || declineText == "Decline" {
		declineText = i18n.Translate(lang, "privacy.consent_decline")
	}
	acceptText := configStringAt(s.config.Values, "server", "privacy", "consent", "buttons", "accept")
	if acceptText == "" || acceptText == "I Agree" {
		acceptText = i18n.Translate(lang, "privacy.consent_accept")
	}
	_, hasConsent := readConsentState(r)
	appName := configStringAt(s.config.Values, "server", "branding", "title")
	if appName == "" || appName == "{project_name}" {
		appName = "Timezones API"
	}
	appDescription := configStringAt(s.config.Values, "server", "branding", "description")
	if appDescription == "" {
		appDescription = "Timezone reference data with REST, GraphQL, web, and command-line access."
	}
	titleSeparator := configStringAt(s.config.Values, "server", "seo", "title_separator")
	if titleSeparator == "" {
		titleSeparator = " - "
	}
	canonicalBase := strings.TrimRight(configStringAt(s.config.Values, "server", "seo", "canonical"), "/")
	if canonicalBase == "" {
		canonicalBase = strings.TrimRight(s.buildURL(r, ""), "/")
	}
	canonicalURL := canonicalBase + r.URL.EscapedPath()
	_, runtimeStamp := s.runtimeCSS()
	_, swaggerThemeStamp := s.generatedThemeCSS("swagger-theme.css")
	_, graphqlThemeStamp := s.generatedThemeCSS("graphql-theme.css")
	data := map[string]interface{}{
		"Theme": theme, "ThemeLabel": i18n.TranslateFormat(lang, "theme.switch", map[string]string{"theme": themeName}),
		"NextTheme": nextTheme(theme), "CSRFToken": csrfToken,
		"BaseURL": baseURL,
		"Lang":    lang, "Direction": direction, "LanguageName": languageName,
		"AppName": appName, "AppDescription": appDescription, "TitleSeparator": titleSeparator,
		"CanonicalURL":      canonicalURL,
		"NoIndex":           configBoolAt(s.config.Values, "server", "seo", "noindex"),
		"OpenGraphEnabled":  configBoolAt(s.config.Values, "server", "seo", "opengraph", "enabled"),
		"OpenGraphType":     configStringAt(s.config.Values, "server", "seo", "opengraph", "type"),
		"OpenGraphSiteName": configStringAt(s.config.Values, "server", "seo", "opengraph", "site_name"),
		"TwitterEnabled":    configBoolAt(s.config.Values, "server", "seo", "twitter", "enabled"),
		"TwitterCard":       configStringAt(s.config.Values, "server", "seo", "twitter", "card"),
		"TwitterCreator":    configStringAt(s.config.Values, "server", "seo", "twitter", "creator"),
		"AssetStamp":        s.assetStamp(),
		"RuntimeCSSStamp":   runtimeStamp,
		"SwaggerThemeStamp": swaggerThemeStamp,
		"GraphQLThemeStamp": graphqlThemeStamp,
		"ToastDuration":     configIntAt(s.currentConfig().Values, "server", "notifications", "webui", "duration"),
		"ToastWarningDuration": configIntAt(s.currentConfig().Values, "server", "notifications", "webui", "warning_duration"),
		"Version":           s.version, "BuildDate": formatOperatorBuildDate(s.buildDate),
		"HasConsentCookie": hasConsent, "ConsentMessage": message,
		"ConsentPolicyURL": policyURL, "ConsentPolicyText": policyText,
		"ConsentDeclineText": declineText, "ConsentAcceptText": acceptText,
		"DataSold":     configBoolAt(s.config.Values, "server", "privacy", "data", "sold"),
		"OperatorHTML": func(name string) template.HTML { return s.operatorHTML(r, name) },
		"OperatorFooterConfigured": func() bool {
			_, _, configured := s.operatorContentSource(r, "footer")
			return configured
		}(),
	}
	if s.torStatus != nil {
		if status, ok := s.torStatus().(map[string]any); ok {
			data["TorEnabled"], data["TorRunning"] = status["enabled"], status["running"]
			data["OnionAddress"] = exposedOverlayAddress(s, "tor", status)
		}
	}
	if s.i2pStatus != nil {
		if status, ok := s.i2pStatus().(map[string]any); ok {
			data["I2PEnabled"], data["I2PRunning"] = status["enabled"], status["running"]
			data["I2PAddress"] = exposedOverlayAddress(s, "i2p", status)
		}
	}
	return data, nil
}

func (s *Server) pageContent(page string) pageInfo {
	switch page {
	case "about":
		return pageInfo{
			Title:       "About Timezones API",
			Description: "A public reference dataset of world timezones, with REST, GraphQL, web, and command-line access.",
			Body:        "Timezones provides timezone names, abbreviations, UTC offsets, daylight-saving flags, readable labels, and IANA identifiers. Its bundled reference data is static for each release; current local time is calculated with the IANA timezone database at request time.",
		}
	case "help":
		return pageInfo{
			Title:       "Help",
			Description: "Use the timezone API, web interface, GraphQL endpoint, or companion command-line client.",
			Body:        "Public timezone reads do not require a credential. Dataset offsets and daylight-saving flags are static reference values; current local time uses IANA timezone rules at request time. The service does not provide future transition schedules.",
		}
	case "privacy":
		return pageInfo{
			Title:       "Privacy",
			Description: "How this service handles visitor data.",
			Body:        "The bundled timezone records contain public reference data, not visitor information. Public timezone reads do not require an account. Browser preferences and request-protection mechanisms may use cookies; deployment operators should document the retention and third-party practices of their own infrastructure.",
		}
	default:
		return pageInfo{
			Title:       "Terms of Service",
			Description: "Terms for use of the Timezones API reference service.",
			Body:        "Using Timezones API means accepting these terms. Stop using the service if you do not agree.",
		}
	}
}

func (s *Server) serveInfoPage(w http.ResponseWriter, r *http.Request, key string) {
	info := s.pageContent(key)
	s.renderInfoPage(w, r, key, info.Title, info.Description, info.Body)
}

func (s *Server) handleAbout(w http.ResponseWriter, r *http.Request) { s.serveInfoPage(w, r, "about") }

func (s *Server) handleHelp(w http.ResponseWriter, r *http.Request) { s.serveInfoPage(w, r, "help") }

func (s *Server) handleMCPHelpPage(w http.ResponseWriter, r *http.Request) {
	data, err := s.pageControls(w, r)
	if err != nil {
		s.renderPageError(w, r, http.StatusInternalServerError, "Internal Server Error", "The page could not be prepared.")
		return
	}
	data["Page"], data["Title"] = "mcp-help", i18n.Translate(requestLanguage(r), "mcp.title")
	data["Description"] = i18n.Translate(requestLanguage(r), "mcp.description")
	data["MCPURL"] = s.buildURL(r, s.apiPrefix()+"/server/mcp")
	data["MCPAliases"] = []string{s.buildURL(r, "/api/mcp"), s.buildURL(r, "/mcp")}
	data["MCPTools"] = s.mcpTools(r)
	data["MCPOperator"] = s.mcpCredentialKind(r) == "operator"
	data["MCPProject"] = configStringAt(s.config.Values, "server", "pages", "help", "mcp")
	if strings.TrimSpace(data["MCPProject"].(string)) == "" {
		data["MCPProject"] = i18n.Translate(requestLanguage(r), "mcp.project_default")
	}
	data["OpenAPIPageURL"] = s.buildURL(r, "/server/docs/swagger")
	allowOfflinePage(data, r)
	if err := renderTemplate(w, "base.html", data); err != nil {
		s.renderPageError(w, r, http.StatusInternalServerError, "Internal Server Error", "MCP help could not be displayed.")
	}
}

func (s *Server) handlePrivacy(w http.ResponseWriter, r *http.Request) {
	data, err := s.pageControls(w, r)
	if err != nil {
		s.renderPageError(w, r, http.StatusInternalServerError, "Internal Server Error", "The page could not be prepared.")
		return
	}
	lang := requestLanguage(r)
	data["Page"], data["Title"], data["Description"], data["Body"] = "privacy",
		i18n.Translate(lang, "privacy.title"), i18n.Translate(lang, "privacy.description"), i18n.Translate(lang, "privacy.body")
	data["Privacy"] = s.privacyPageData(r)
	allowOfflinePage(data, r)
	if err := renderTemplate(w, "base.html", data); err != nil {
		s.renderPageError(w, r, http.StatusInternalServerError, "Internal Server Error", "The privacy page could not be displayed.")
	}
}

func (s *Server) handleTerms(w http.ResponseWriter, r *http.Request) { s.serveInfoPage(w, r, "terms") }

func (s *Server) handleSwaggerPage(w http.ResponseWriter, r *http.Request) {
	data, err := s.pageControls(w, r)
	if err != nil {
		s.renderPageError(w, r, http.StatusInternalServerError, "Internal Server Error", "The page could not be prepared.")
		return
	}
	data["Page"], data["Title"] = "swagger", i18n.Translate(requestLanguage(r), "swagger.title")
	data["Description"] = i18n.Translate(requestLanguage(r), "swagger.description")
	data["OpenAPIURL"] = s.buildURL(r, s.apiPrefix()+"/server/swagger")
	if err := renderTemplate(w, "base.html", data); err != nil {
		s.renderPageError(w, r, http.StatusInternalServerError, "Internal Server Error", "API documentation could not be displayed.")
	}
}

func (s *Server) handleGraphQLPage(w http.ResponseWriter, r *http.Request) {
	s.renderInfoPage(w, r, "graphql", "GraphQL Explorer", "Run read-only GraphQL queries against the timezone dataset.", "Queries are limited to 8 KiB and a maximum depth of four fields.")
}

func (s *Server) currentTime(r *http.Request) (map[string]string, error) {
	identifier := chi.URLParam(r, "*")
	decoded, err := url.PathUnescape(identifier)
	if err != nil || decoded == "" || len(decoded) > 128 {
		return nil, fmt.Errorf("invalid IANA timezone identifier")
	}
	location, err := time.LoadLocation(decoded)
	if err != nil {
		return nil, fmt.Errorf("unknown IANA timezone identifier")
	}
	current := time.Now().In(location)
	_, offset := current.Zone()
	minutes := offset / 60
	sign := "+"
	if minutes < 0 {
		sign = "-"
		minutes = -minutes
	}
	return map[string]string{
		"timezone":     decoded,
		"current_time": current.Format(time.RFC3339),
		"utc_offset":   fmt.Sprintf("%s%02d:%02d", sign, minutes/60, minutes%60),
	}, nil
}

func (s *Server) handleCurrentTimeAPI(w http.ResponseWriter, r *http.Request) {
	result, err := s.currentTime(r)
	if err != nil {
		respondError(w, http.StatusBadRequest, "Invalid IANA timezone identifier")
		return
	}
	respondJSON(w, http.StatusOK, APIResponse{OK: true, Data: result})
}

func (s *Server) handleCurrentTimePage(w http.ResponseWriter, r *http.Request) {
	result, err := s.currentTime(r)
	if err != nil {
		s.handleNotFound(w, r)
		return
	}
	data, err := s.pageControls(w, r)
	if err != nil {
		s.renderPageError(w, r, http.StatusInternalServerError, "Internal Server Error", "The page could not be prepared.")
		return
	}
	data["Page"], data["Title"] = "current-time", i18n.TranslateFormat(requestLanguage(r), "current_time.title", map[string]string{"timezone": result["timezone"]})
	allowOfflinePage(data, r)
	data["Timezone"], data["CurrentTime"], data["UTCOffset"] = result["timezone"], result["current_time"], result["utc_offset"]
	if err := renderTemplate(w, "base.html", data); err != nil {
		s.renderPageError(w, r, http.StatusInternalServerError, "Internal Server Error", "The timezone page could not be displayed.")
	}
}

func (s *Server) handleTimezoneCollectionPage(w http.ResponseWriter, r *http.Request) {
	path := strings.TrimPrefix(r.URL.Path, "/timezones")
	records := s.tzService.GetAll()
	title := "Timezones"
	switch {
	case path == "/search":
		query := strings.TrimSpace(r.URL.Query().Get("q"))
		if query == "" || len(query) > 128 {
			s.renderPageError(w, r, http.StatusBadRequest, "Invalid search", "Search query must be between 1 and 128 bytes.")
			return
		}
		records, title = s.tzService.Search(query), "Search results for "+query
	case path == "/random":
		if len(records) == 0 {
			s.handleNotFound(w, r)
			return
		}
		records = []timezones.Timezone{records[rand.Intn(len(records))]}
		title = "Random timezone"
	case chi.URLParam(r, "offset") != "":
		offset, err := strconv.ParseFloat(chi.URLParam(r, "offset"), 64)
		if err != nil || math.IsNaN(offset) || math.IsInf(offset, 0) || offset < -14 || offset > 14 {
			s.renderPageError(w, r, http.StatusBadRequest, "Invalid UTC offset", "UTC offset must be between -14 and +14 hours.")
			return
		}
		records, title = s.tzService.GetByOffset(offset), fmt.Sprintf("Timezones at UTC%+.2f", offset)
	case chi.URLParam(r, "abbr") != "":
		abbr := chi.URLParam(r, "abbr")
		records, title = s.tzService.GetByAbbr(abbr), "Timezones abbreviated "+abbr
	case strings.HasPrefix(r.URL.Path, "/timezones/utc/"):
		identifier, err := url.PathUnescape(chi.URLParam(r, "*"))
		if err != nil {
			s.handleNotFound(w, r)
			return
		}
		match := s.tzService.GetByUTC(identifier)
		if match == nil {
			s.handleNotFound(w, r)
			return
		}
		records, title = []timezones.Timezone{*match}, "Timezone "+identifier
	case chi.URLParam(r, "value") != "":
		value := chi.URLParam(r, "value")
		match := s.tzService.GetByValue(value)
		if match == nil {
			s.handleNotFound(w, r)
			return
		}
		records, title = []timezones.Timezone{*match}, match.Value
	}
	paged, pagination, err := paginateTimezones(records, r)
	if err != nil {
		s.renderPageError(w, r, http.StatusBadRequest, "Invalid pagination", "Page must be positive and limit must be a positive integer.")
		return
	}
	data, err := s.pageControls(w, r)
	if err != nil {
		s.renderPageError(w, r, http.StatusInternalServerError, "Internal Server Error", "The page could not be prepared.")
		return
	}
	data["Page"], data["Title"], data["Records"], data["Pagination"] = "timezones", title, paged, pagination
	if !strings.Contains(r.URL.Path, "/search") {
		allowOfflinePage(data, r)
	}
	data["SearchQuery"] = r.URL.Query().Get("q")
	data["RecordsLabel"] = strings.ReplaceAll(
		i18n.TranslatePlural(requestLanguage(r), "plurals.records", pagination.Total),
		"{count}", strconv.Itoa(pagination.Total),
	)
	data["PageLabel"] = i18n.TranslateFormat(requestLanguage(r), "common.page_of", map[string]string{
		"current": strconv.Itoa(pagination.Page),
		"total":   strconv.Itoa(pagination.Pages),
	})
	if pagination.Page > 1 {
		query := r.URL.Query()
		query.Set("page", strconv.Itoa(pagination.Page-1))
		data["PreviousURL"] = "?" + query.Encode()
	}
	if pagination.Page < pagination.Pages {
		query := r.URL.Query()
		query.Set("page", strconv.Itoa(pagination.Page+1))
		data["NextURL"] = "?" + query.Encode()
	}
	if err := renderTemplate(w, "base.html", data); err != nil {
		s.renderPageError(w, r, http.StatusInternalServerError, "Internal Server Error", "Timezone records could not be displayed.")
	}
}

func (s *Server) handleStatsPage(w http.ResponseWriter, r *http.Request) {
	data, err := s.pageControls(w, r)
	if err != nil {
		s.renderPageError(w, r, http.StatusInternalServerError, "Internal Server Error", "The page could not be prepared.")
		return
	}
	stats := s.tzService.GetStats()
	stats["version"], stats["count"] = s.version, s.tzService.Count()
	title := i18n.Translate(requestLanguage(r), "stats.title")
	if r.URL.Path == "/count" {
		title = i18n.Translate(requestLanguage(r), "stats.count_title")
	}
	data["Page"], data["Title"], data["Stats"] = "stats", title, stats
	allowOfflinePage(data, r)
	if err := renderTemplate(w, "base.html", data); err != nil {
		s.renderPageError(w, r, http.StatusInternalServerError, "Internal Server Error", "Statistics could not be displayed.")
	}
}

func (s *Server) serveInfoAPI(w http.ResponseWriter, r *http.Request, key string) {
	info := s.pageContent(key)
	data := map[string]any{"title": info.Title, "description": info.Description, "content": info.Body}
	switch key {
	case "about", "terms":
		content, format, ok := s.operatorContentSource(r, key)
		if !ok || strings.TrimSpace(content) == "" {
			if key == "about" {
				content = builtInAboutMarkdown(s)
			} else {
				content = builtInTermsMarkdown(s)
			}
			format = "md"
		}
		formatName := map[string]string{"md": "markdown", "html": "html", "txt": "text"}[format]
		data = map[string]any{"title": info.Title, "content": content, "format": formatName}
	case "help":
		data["format"] = "markdown"
		delete(data, "description")
		data["pages"] = s.registeredHelpPagesAPI(requestLanguage(r))
	}
	respondJSON(w, http.StatusOK, APIResponse{OK: true, Data: data})
}

func builtInAboutMarkdown(s *Server) string {
	return "# Timezones API\n\n" +
		"A comprehensive reference dataset of world timezones. Each record includes a display name, abbreviation, UTC offset, daylight-saving flag, readable label, and associated IANA identifiers. The bundled timezone data is static for each release; current local time uses the server's IANA timezone database.\n\n" +
		"## Features\n\n" +
		"- Browse and search timezone records by name, abbreviation, or IANA identifier.\n" +
		"- Filter records by UTC offset and daylight-saving status.\n" +
		"- Look up current local time for an IANA timezone.\n" +
		"- Access the data through REST, GraphQL, the web interface, and the companion `timezones-cli` client.\n\n" +
		"## Links\n\n" +
		"- [Source code](https://github.com/apimgr/timezones)\n" +
		"- [Documentation](https://apimgr-timezones.readthedocs.io/en/latest/)\n" +
		"- [License](https://github.com/apimgr/timezones/blob/main/LICENSE.md)\n\n" +
		"## Attribution\n\n" +
		"The timezone dataset is sourced from [dmfilipenko/timezones.json](https://github.com/dmfilipenko/timezones.json). IP geolocation uses DB-IP data."
}

func builtInTermsMarkdown(s *Server) string {
	appName := configStringAt(s.currentConfig().Values, "server", "branding", "title")
	if strings.TrimSpace(appName) == "" || appName == "{project_name}" {
		appName = "Timezones API"
	}
	return "## Acceptance\n\nUsing " + appName + " means accepting these terms; stop using it if you do not agree.\n\n" +
		"## Acceptable use\n\nNo unlawful use, abuse of other people, attempt to bypass rate limits or access controls, or testing beyond the [security policy](/server/security/policy).\n\n" +
		"## Liability\n\nThe service is provided as is, without warranty of any kind. To the extent the law allows, the operator is not liable for loss arising from its use.\n\n" +
		"## Changes\n\nThese terms may change. The current text on this page applies from the moment it is published.\n\n" +
		"## Governing law\n\nThe laws of the United States apply, without regard to conflict-of-law rules, unless the operator's own terms text names another jurisdiction."
}

func (s *Server) handleAboutAPI(w http.ResponseWriter, r *http.Request) {
	s.serveInfoAPI(w, r, "about")
}

func (s *Server) handleHelpAPI(w http.ResponseWriter, r *http.Request) { s.serveInfoAPI(w, r, "help") }

func (s *Server) handleMCPHelpAPI(w http.ResponseWriter, r *http.Request) {
	project := configStringAt(s.config.Values, "server", "pages", "help", "mcp")
	if strings.TrimSpace(project) == "" {
		project = i18n.Translate(requestLanguage(r), "mcp.project_default")
	}
	respondJSON(w, http.StatusOK, APIResponse{OK: true, Data: map[string]any{
		"enabled": true,
		"url":     s.buildURL(r, s.apiPrefix()+"/server/mcp"),
		"aliases": []string{s.buildURL(r, "/api/mcp"), s.buildURL(r, "/mcp")},
		"auth":    map[string]string{"scheme": "Bearer"},
		"tools":   s.mcpTools(r),
		"project": project,
	}})
}

func (s *Server) handlePrivacyAPI(w http.ResponseWriter, r *http.Request) {
	view := s.privacyPageData(r)
	data := view["Data"].(map[string]any)
	cookies := view["Cookies"].(map[string]any)
	retention := view["Retention"].(map[string]any)
	thirdParty := view["ThirdParty"].(map[string]any)
	tracking := view["Tracking"].(map[string]any)
	cookieAPI := func(value any) map[string]any {
		entry, _ := value.(map[string]any)
		return map[string]any{"enabled": entry["Enabled"], "description": entry["Description"]}
	}
	respondJSON(w, http.StatusOK, APIResponse{OK: true, Data: map[string]any{
		"summary": map[string]any{"data_stored_on_server": data["StoredOnServer"], "data_sold": data["Sold"], "user_control": true},
		"cookies": map[string]any{
			"essential": cookieAPI(cookies["Essential"]), "preferences": cookieAPI(cookies["Preferences"]), "analytics": cookieAPI(cookies["Analytics"]),
		},
		"data":        map[string]any{"sold": data["Sold"], "stored_on_server": data["StoredOnServer"], "sharing": data["Sharing"]},
		"tracking":    map[string]any{"enabled": tracking["Enabled"], "type": tracking["Type"], "type_name": tracking["Type"]},
		"retention":   map[string]any{"period": retention["Period"], "export_available": retention["ExportAvailable"], "deletion_available": retention["DeletionAvailable"]},
		"third_party": map[string]any{"services": thirdParty["Services"]},
		"ccpa":        map[string]any{"applicable": data["Sold"], "opt_out_url": "/server/privacy#ccpa-opt-out", "user_opted_out": view["CCPAOptedOut"]},
		"content":     map[string]any{"consent_message": view["ConsentMessage"], "data_usage": view["DataUsage"]},
	}})
}

func (s *Server) handleTermsAPI(w http.ResponseWriter, r *http.Request) {
	s.serveInfoAPI(w, r, "terms")
}

func (s *Server) handleOpenAPI(w http.ResponseWriter, r *http.Request) {
	spec := s.openAPISpec(r)
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(spec); err != nil {
		return
	}
}

func (s *Server) handleSitemap(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/xml; charset=utf-8")
	w.Header().Set("Cache-Control", "public, max-age=300")
	type sitemapEntry struct {
		path       string
		priority   string
		changefreq string
	}
	locations := make([]sitemapEntry, 0)
	for _, route := range s.routeRegistry().Routes() {
		if !route.Page || !route.Sitemap || route.Method != http.MethodGet || strings.ContainsAny(route.Path, "{}*") {
			continue
		}
		priority, changefreq := "0.7", "weekly"
		if route.Path == "/" {
			priority, changefreq = "1.0", "daily"
		}
		locations = append(locations, sitemapEntry{path: route.Path, priority: priority, changefreq: changefreq})
	}
	seen := make(map[string]struct{})
	for _, timezone := range s.tzService.GetAll() {
		for _, identifier := range timezone.UTC {
			path := "/timezones/utc/" + identifier
			if _, exists := seen[path]; exists {
				continue
			}
			seen[path] = struct{}{}
			locations = append(locations, sitemapEntry{path: path, priority: "0.6", changefreq: "weekly"})
		}
	}
	_, _ = fmt.Fprintln(w, `<?xml version="1.0" encoding="UTF-8"?>`)
	_, _ = fmt.Fprintln(w, `<urlset xmlns="http://www.sitemaps.org/schemas/sitemap/0.9">`)
	lastmod := ""
	if built, err := time.Parse(time.RFC3339, s.buildDate); err == nil {
		lastmod = "<lastmod>" + built.Format("2006-01-02") + "</lastmod>"
	}
	for _, entry := range locations {
		if registeredPageSitemapExcluded(s, entry.path) {
			continue
		}
		if !robotsAllows(entry.path, s.config.WebRobots.Allow, s.config.WebRobots.Deny) {
			continue
		}
		loc := new(strings.Builder)
		_ = xml.EscapeText(loc, []byte(s.buildURL(r, entry.path)))
		_, _ = fmt.Fprintf(w, "<url><loc>%s</loc>%s<changefreq>%s</changefreq><priority>%s</priority></url>\n", loc.String(), lastmod, entry.changefreq, entry.priority)
	}
	_, _ = fmt.Fprintln(w, `</urlset>`)
}

func robotsAllows(path string, allow, deny []string) bool {
	allowed := len(allow) == 0
	for _, rule := range allow {
		if strings.HasPrefix(path, rule) {
			allowed = true
		}
	}
	for _, rule := range deny {
		if strings.HasPrefix(path, rule) {
			return false
		}
	}
	return allowed
}

func (s *Server) handleLLMSTxt(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, _ = fmt.Fprintln(w, "# Timezones API")
	_, _ = fmt.Fprintln(w, "Public timezone reference data with REST, GraphQL, browser pages, owner-token management, and an authenticated MCP endpoint.")
	_, _ = fmt.Fprintln(w, "")
	_, _ = fmt.Fprintln(w, "## API")
	routes := s.routeRegistry().Listed()
	for _, route := range routes {
		if route.Page || !(strings.HasPrefix(route.Path, "/api/") || strings.HasPrefix(route.Path, "/cli/")) {
			continue
		}
		path := strings.ReplaceAll(route.Path, "{api_version}", strings.TrimPrefix(s.apiPrefix(), "/api/"))
		_, _ = fmt.Fprintf(w, "- %s %s — %s\n", route.Method, s.buildURL(r, path), route.Summary)
	}
	_, _ = fmt.Fprintln(w, "")
	_, _ = fmt.Fprintln(w, "## Pages")
	for _, route := range routes {
		if route.Page && route.Method == http.MethodGet {
			_, _ = fmt.Fprintf(w, "- %s — %s\n", route.Path, route.Summary)
		}
	}
}
