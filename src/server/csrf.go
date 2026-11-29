package server

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"path"
	"strings"
)

const csrfTokenNonceBytes = 32

func (s *Server) ensureCSRFToken(w http.ResponseWriter, r *http.Request) (string, error) {
	if !s.csrfEnabled() {
		return "", nil
	}
	secret, err := s.csrfSecret()
	if err != nil {
		return "", err
	}
	defer clear(secret)
	if cookie, err := r.Cookie("csrf_token"); err == nil && validCSRFToken(cookie.Value, secret) {
		return cookie.Value, nil
	}
	token, err := newCSRFToken(secret)
	if err != nil {
		return "", err
	}
	http.SetCookie(w, &http.Cookie{
		Name: "csrf_token", Value: token, Path: "/", MaxAge: 31536000,
		SameSite: http.SameSiteStrictMode, Secure: s.csrfCookieSecure(r), HttpOnly: false,
	})
	return token, nil
}

func (s *Server) renewCSRFToken(w http.ResponseWriter, r *http.Request) error {
	if !s.csrfEnabled() {
		return nil
	}
	secret, err := s.csrfSecret()
	if err != nil {
		return err
	}
	defer clear(secret)
	token, err := newCSRFToken(secret)
	if err != nil {
		return err
	}
	http.SetCookie(w, &http.Cookie{
		Name: "csrf_token", Value: token, Path: "/", MaxAge: 31536000,
		SameSite: http.SameSiteStrictMode, Secure: s.csrfCookieSecure(r), HttpOnly: false,
	})
	return nil
}

func (s *Server) csrfSecret() ([]byte, error) {
	if s == nil || s.db == nil {
		return nil, errors.New("CSRF secret storage is unavailable")
	}
	encoded, err := s.db.GetSecret(context.Background(), "csrf_token_secret")
	if err != nil {
		return nil, fmt.Errorf("load CSRF secret: %w", err)
	}
	secret, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil || len(secret) != sha256.Size {
		clear(secret)
		return nil, errors.New("stored CSRF secret is invalid")
	}
	return secret, nil
}

func newCSRFToken(secret []byte) (string, error) {
	nonce := make([]byte, csrfTokenNonceBytes)
	if _, err := rand.Read(nonce); err != nil {
		return "", fmt.Errorf("generate CSRF token: %w", err)
	}
	mac := csrfTokenMAC(secret, nonce)
	return hex.EncodeToString(nonce) + "." + hex.EncodeToString(mac), nil
}

func validCSRFToken(token string, secret []byte) bool {
	nonceHex, macHex, ok := strings.Cut(token, ".")
	if !ok || len(nonceHex) != csrfTokenNonceBytes*2 || len(macHex) != sha256.Size*2 {
		return false
	}
	nonce, nonceErr := hex.DecodeString(nonceHex)
	provided, macErr := hex.DecodeString(macHex)
	if nonceErr != nil || macErr != nil {
		return false
	}
	expected := csrfTokenMAC(secret, nonce)
	return subtle.ConstantTimeCompare(provided, expected) == 1
}

func csrfTokenMAC(secret, nonce []byte) []byte {
	mac := hmac.New(sha256.New, secret)
	_, _ = mac.Write([]byte("timezones/csrf/v1\x00"))
	_, _ = mac.Write(nonce)
	return mac.Sum(nil)
}

func csrfRequestValid(r *http.Request, secret []byte) bool {
	if r == nil {
		return false
	}
	cookie, err := r.Cookie("csrf_token")
	if err != nil || !validCSRFToken(cookie.Value, secret) {
		return false
	}
	if err := r.ParseForm(); err != nil {
		return false
	}
	formToken, headerToken := r.Form.Get("csrf_token"), r.Header.Get("X-CSRF-Token")
	if formToken == "" {
		formToken = headerToken
	} else if headerToken != "" && subtle.ConstantTimeCompare([]byte(formToken), []byte(headerToken)) != 1 {
		return false
	}
	return len(formToken) == len(cookie.Value) && subtle.ConstantTimeCompare([]byte(cookie.Value), []byte(formToken)) == 1
}

func (s *Server) csrfRequestValid(r *http.Request) bool {
	if r == nil {
		return false
	}
	if !s.csrfEnabled() || csrfRequestBypassed(r) || s.csrfPathExempt(r.URL.Path) {
		return true
	}
	secret, err := s.csrfSecret()
	if err != nil {
		return false
	}
	defer clear(secret)
	return csrfRequestValid(r, secret)
}

func (s *Server) csrfEnabled() bool {
	if s == nil || s.currentConfig() == nil || !configBoolPathSet(s.currentConfig().Values, "server", "csrf", "enabled") {
		return true
	}
	return configBoolAt(s.currentConfig().Values, "server", "csrf", "enabled")
}

func (s *Server) csrfCookieSecure(r *http.Request) bool {
	var configured any
	if s != nil && s.currentConfig() != nil {
		configured = valueAtPath(s.currentConfig().Values, "server", "csrf", "secure")
	}
	if secure, ok := configured.(bool); ok {
		return secure
	}
	value, _ := configured.(string)
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "true", "yes", "1":
		return true
	case "false", "no", "0":
		return false
	default:
		return strings.EqualFold(schemeForRequest(r), "https")
	}
}

func (s *Server) csrfPathExempt(requestPath string) bool {
	var configured any
	if s != nil && s.currentConfig() != nil {
		configured = valueAtPath(s.currentConfig().Values, "server", "csrf", "exempt_paths")
	}
	var patterns []string
	switch values := configured.(type) {
	case []any:
		for _, value := range values {
			if pattern, ok := value.(string); ok {
				patterns = append(patterns, pattern)
			}
		}
	case []string:
		patterns = values
	}
	for _, pattern := range patterns {
		if matched, err := path.Match(pattern, requestPath); err == nil && matched {
			return true
		}
	}
	return false
}

func csrfRequestBypassed(r *http.Request) bool {
	if r == nil || strings.HasPrefix(r.URL.Path, "/api/") {
		return true
	}
	switch r.Method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return true
	}
	if fields := strings.Fields(r.Header.Get("Authorization")); len(fields) > 0 && strings.EqualFold(fields[0], "Bearer") {
		return true
	}
	return strings.EqualFold(r.Header.Get("Upgrade"), "websocket")
}

func valueAtPath(values map[string]any, keys ...string) any {
	var current any = values
	for _, key := range keys {
		object, ok := current.(map[string]any)
		if !ok {
			return nil
		}
		current = object[key]
	}
	return current
}
