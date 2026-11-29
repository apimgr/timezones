package server

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math/big"
	"net/http"
	"strings"
	"time"

	"github.com/apimgr/timezones/src/database"
	"github.com/go-chi/chi/v5"
)

const tokenAlphabet = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"

func randomBase62(length int) (string, error) {
	limit := big.NewInt(int64(len(tokenAlphabet)))
	var result strings.Builder
	result.Grow(length)
	for result.Len() < length {
		value, err := rand.Int(rand.Reader, limit)
		if err != nil {
			return "", err
		}
		result.WriteByte(tokenAlphabet[value.Int64()])
	}
	return result.String(), nil
}

func uuidV7() (string, error) {
	value := make([]byte, 16)
	if _, err := rand.Read(value); err != nil {
		return "", err
	}
	millis := uint64(time.Now().UnixMilli())
	value[0] = byte(millis >> 40)
	value[1] = byte(millis >> 32)
	value[2] = byte(millis >> 24)
	value[3] = byte(millis >> 16)
	value[4] = byte(millis >> 8)
	value[5] = byte(millis)
	value[6] = value[6]&0x0f | 0x70
	value[8] = value[8]&0x3f | 0x80
	encoded := hex.EncodeToString(value)
	return encoded[:8] + "-" + encoded[8:12] + "-" + encoded[12:16] + "-" + encoded[16:20] + "-" + encoded[20:], nil
}

func (s *Server) issuePrimaryTokenAPI(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !s.allowTokenStrict(w, r, tokenStrictKey(r, "")) {
		return
	}
	if version := chi.URLParam(r, "api_version"); version != "" && version != s.config.Server.APIVersion {
		respondError(w, http.StatusNotFound, "API version not found")
		return
	}
	if s.db == nil {
		respondError(w, http.StatusServiceUnavailable, "Persistent storage is unavailable")
		return
	}
	valid, err := hasValidAPICredential(r, s)
	if err != nil {
		respondError(w, http.StatusServiceUnavailable, "Credential storage is unavailable")
		return
	}
	if valid {
		respondError(w, http.StatusConflict, "A valid token is already presented")
		return
	}
	key, err := encryptionKey(s.config.Values)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "Token encryption is unavailable")
		return
	}
	randomPart, err := randomBase62(32)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "Unable to create token")
		return
	}
	ownerID, err := uuidV7()
	if err != nil {
		respondError(w, http.StatusInternalServerError, "Unable to create owner")
		return
	}
	tokenID, err := uuidV7()
	if err != nil {
		respondError(w, http.StatusInternalServerError, "Unable to create token")
		return
	}
	rawToken := "own_" + randomPart
	hash := sha256.Sum256([]byte(rawToken))
	ciphertext, err := encryptToken(key, rawToken)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "Unable to protect token")
		return
	}
	stamp := time.Now().Unix()
	err = s.db.CreateOwnerPrimary(r.Context(), database.TokenIssue{
		ID: tokenID, OwnerID: ownerID, Kind: "primary", Hash: hex.EncodeToString(hash[:]),
		Prefix: rawToken[:12], Last4: rawToken[len(rawToken)-4:], Encrypted: ciphertext, CreatedAt: stamp,
	}, "issue")
	if err != nil {
		respondError(w, http.StatusInternalServerError, "Unable to issue token")
		return
	}
	respondJSON(w, http.StatusCreated, APIResponse{OK: true, Data: map[string]string{"owner_token": rawToken}})
}

func hasValidAPICredential(r *http.Request, s *Server) (bool, error) {
	const prefix = "Bearer "
	authorization := r.Header.Get("Authorization")
	if !strings.HasPrefix(authorization, prefix) {
		return false, nil
	}
	token := strings.TrimSpace(strings.TrimPrefix(authorization, prefix))
	if token == "" {
		return false, nil
	}
	operatorToken := configStringAt(s.config.Values, "server", "token")
	operatorHash := sha256.Sum256([]byte(operatorToken))
	presentedHash := sha256.Sum256([]byte(token))
	if operatorToken != "" && subtle.ConstantTimeCompare(operatorHash[:], presentedHash[:]) == 1 {
		return true, nil
	}
	if s.db == nil {
		return false, nil
	}
	hash := sha256.Sum256([]byte(token))
	encodedHash := hex.EncodeToString(hash[:])
	_, err := s.db.AuthenticateToken(r.Context(), encodedHash)
	if err == database.ErrTokenNotFound {
		return false, nil
	}
	return err == nil, err
}

func encryptionKey(values map[string]any) ([]byte, error) {
	encoded := configStringAt(values, "server", "security", "encryption_key")
	key, err := base64.RawStdEncoding.DecodeString(encoded)
	if err != nil {
		key, err = base64.StdEncoding.DecodeString(encoded)
	}
	if err != nil || len(key) != 32 {
		return nil, fmt.Errorf("invalid encryption key")
	}
	return key, nil
}

func encryptToken(key []byte, token string) (string, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return "", err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	nonce := make([]byte, aead.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	ciphertext := aead.Seal(nil, nonce, []byte(token), nil)
	return "enc:v1:" + base64.RawStdEncoding.EncodeToString(append(nonce, ciphertext...)), nil
}

func decryptToken(key []byte, encoded string) (string, error) {
	if !strings.HasPrefix(encoded, "enc:v1:") {
		return "", fmt.Errorf("unsupported token ciphertext")
	}
	data, err := base64.RawStdEncoding.DecodeString(strings.TrimPrefix(encoded, "enc:v1:"))
	if err != nil {
		data, err = base64.StdEncoding.DecodeString(strings.TrimPrefix(encoded, "enc:v1:"))
	}
	if err != nil {
		return "", fmt.Errorf("decode token ciphertext: %w", err)
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return "", err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	if len(data) < aead.NonceSize() {
		return "", fmt.Errorf("invalid token ciphertext")
	}
	plain, err := aead.Open(nil, data[:aead.NonceSize()], data[aead.NonceSize():], nil)
	if err != nil {
		return "", fmt.Errorf("decrypt token ciphertext: %w", err)
	}
	return string(plain), nil
}

func setOwnerTokenCookie(w http.ResponseWriter, r *http.Request, token string, maxAge time.Duration) {
	if maxAge <= 0 {
		maxAge = 365 * 24 * time.Hour
	}
	http.SetCookie(w, &http.Cookie{Name: ownerTokenCookieName, Value: token, Path: "/", MaxAge: int(maxAge.Seconds()), HttpOnly: true, Secure: strings.EqualFold(schemeForRequest(r), "https"), SameSite: http.SameSiteStrictMode})
}

func clearOwnerTokenCookie(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, &http.Cookie{Name: ownerTokenCookieName, Value: "", Path: "/", MaxAge: -1, HttpOnly: true, Secure: strings.EqualFold(schemeForRequest(r), "https"), SameSite: http.SameSiteStrictMode})
}

func authenticateOwnerRequest(r *http.Request, s *Server, allowCookie bool) (database.TokenIdentity, error) {
	const bearer = "Bearer "
	token := ""
	if header := r.Header.Get("Authorization"); strings.HasPrefix(header, bearer) {
		token = strings.TrimSpace(strings.TrimPrefix(header, bearer))
	} else if allowCookie {
		if cookie, err := r.Cookie(ownerTokenCookieName); err == nil {
			token = cookie.Value
		}
	}
	if token == "" {
		return database.TokenIdentity{}, database.ErrTokenNotFound
	}
	operator := configStringAt(s.config.Values, "server", "token")
	operatorHash, presentedHash := sha256.Sum256([]byte(operator)), sha256.Sum256([]byte(token))
	if operator != "" && subtle.ConstantTimeCompare(operatorHash[:], presentedHash[:]) == 1 {
		return database.TokenIdentity{Kind: "operator"}, nil
	}
	hash := sha256.Sum256([]byte(token))
	identity, err := s.db.AuthenticateToken(r.Context(), hex.EncodeToString(hash[:]))
	if err != nil {
		return database.TokenIdentity{}, err
	}
	if allowCookie && identity.Kind != "primary" {
		return database.TokenIdentity{}, database.ErrTokenNotFound
	}
	return identity, nil
}

func tokenMaxLinked(s *Server) int {
	current := any(s.config.Values)
	for _, key := range []string{"server", "tokens", "max_linked"} {
		object, ok := current.(map[string]any)
		if !ok {
			return 25
		}
		current = object[key]
	}
	switch value := current.(type) {
	case int:
		if value > 0 {
			return value
		}
	case int64:
		if value > 0 {
			return int(value)
		}
	case float64:
		if value > 0 {
			return int(value)
		}
	}
	return 25
}

func tokenStrictKey(r *http.Request, ownerID string) string {
	if ownerID != "" {
		return "owner:" + ownerID
	}
	return "ip:" + rateLimitClientAddress(r.RemoteAddr)
}

func requirePrimaryAPIToken(w http.ResponseWriter, r *http.Request, s *Server, strict bool) (database.TokenIdentity, bool) {
	if s.db == nil {
		if strict {
			_ = s.allowTokenStrict(w, r, tokenStrictKey(r, ""))
		}
		respondError(w, http.StatusServiceUnavailable, "Persistent storage is unavailable")
		return database.TokenIdentity{}, false
	}
	identity, err := authenticateOwnerRequest(r, s, false)
	if strict {
		key := tokenStrictKey(r, "")
		if err == nil && identity.Kind == "primary" {
			key = tokenStrictKey(r, identity.OwnerID)
		}
		if !s.allowTokenStrict(w, r, key) {
			return database.TokenIdentity{}, false
		}
	}
	if err != nil {
		if err != database.ErrTokenNotFound {
			respondError(w, http.StatusServiceUnavailable, "Credential storage is unavailable")
			return database.TokenIdentity{}, false
		}
		respondError(w, http.StatusUnauthorized, "A valid primary token is required")
		return database.TokenIdentity{}, false
	}
	if identity.Kind != "primary" {
		respondError(w, http.StatusForbidden, "Primary token management is required")
		return database.TokenIdentity{}, false
	}
	return identity, true
}

func (s *Server) listOwnerTokensAPI(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	identity, ok := requirePrimaryAPIToken(w, r, s, false)
	if !ok {
		return
	}
	entries, err := s.db.ListOwnerTokens(r.Context(), identity.OwnerID)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "Unable to list tokens")
		return
	}
	var primary any
	linked := make([]map[string]any, 0)
	for _, entry := range entries {
		item := tokenSummaryJSON(entry)
		if entry.Kind == "primary" {
			primary = item
		} else {
			linked = append(linked, item)
		}
	}
	if primary == nil {
		respondError(w, http.StatusUnauthorized, "A valid primary token is required")
		return
	}
	respondJSON(w, http.StatusOK, APIResponse{OK: true, Data: map[string]any{"primary": primary, "linked": linked, "max_linked": tokenMaxLinked(s)}})
}

func (s *Server) revealPrimaryTokenAPI(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	identity, ok := requirePrimaryAPIToken(w, r, s, true)
	if !ok {
		return
	}
	summary, encrypted, err := s.db.RevealToken(r.Context(), identity.OwnerID, identity.TokenID, "primary", "api")
	if err != nil {
		tokenDBError(w, err)
		return
	}
	key, err := encryptionKey(s.config.Values)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "Token decryption is unavailable")
		return
	}
	raw, err := DecryptStoredToken(r.Context(), s.db, summary.ID, encrypted, key)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "Token decryption failed")
		return
	}
	data := tokenSummaryJSON(summary)
	data["owner_token"] = raw
	respondJSON(w, http.StatusOK, APIResponse{OK: true, Data: data})
}

func (s *Server) rotatePrimaryTokenAPI(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	identity, ok := requirePrimaryAPIToken(w, r, s, true)
	if !ok {
		return
	}
	key, err := encryptionKey(s.config.Values)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "Token encryption is unavailable")
		return
	}
	raw, issue, err := newTokenIssue(key, identity.OwnerID, "primary", nil, nil)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "Unable to rotate token")
		return
	}
	issue.ID = identity.TokenID
	if err = s.db.RotateToken(r.Context(), identity.OwnerID, identity.TokenID, issue, identity.Hash, "api"); err != nil {
		tokenDBError(w, err)
		return
	}
	respondJSON(w, http.StatusOK, APIResponse{OK: true, Data: map[string]string{"owner_token": raw}})
}

func (s *Server) revokePrimaryTokenAPI(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	identity, ok := requirePrimaryAPIToken(w, r, s, true)
	if !ok {
		return
	}
	var body struct {
		Confirm string `json:"confirm"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || len(body.Confirm) != 4 {
		respondTokenAPIError(w, http.StatusBadRequest, "VALIDATION_FAILED", "The primary token last four characters are required")
		return
	}
	entries, err := s.db.ListOwnerTokens(r.Context(), identity.OwnerID)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "Unable to verify token")
		return
	}
	var last4 string
	for _, entry := range entries {
		if entry.Kind == "primary" {
			last4 = entry.Last4
			break
		}
	}
	if len(last4) != len(body.Confirm) || subtle.ConstantTimeCompare([]byte(last4), []byte(body.Confirm)) != 1 {
		respondTokenAPIError(w, http.StatusBadRequest, "VALIDATION_FAILED", "Primary token confirmation does not match")
		return
	}
	tokens, resources, err := s.db.RevokeOwner(r.Context(), identity.OwnerID, "api", nil)
	if err != nil {
		tokenDBError(w, err)
		return
	}
	respondJSON(w, http.StatusOK, APIResponse{OK: true, Data: map[string]int64{"tokens": tokens, "resources": resources}})
}

func tokenCookieMaxAge(s *Server) time.Duration {
	current := any(s.config.Values)
	for _, key := range []string{"server", "tokens", "cookie_max_age"} {
		object, ok := current.(map[string]any)
		if !ok {
			return 365 * 24 * time.Hour
		}
		current = object[key]
	}
	if value, ok := current.(string); ok {
		if d, err := time.ParseDuration(value); err == nil && d > 0 {
			return d
		}
		if value == "1y" {
			return 365 * 24 * time.Hour
		}
	}
	return 365 * 24 * time.Hour
}

func newTokenIssue(key []byte, ownerID, kind string, name *string, expiresAt *int64) (string, database.TokenIssue, error) {
	part, err := randomBase62(32)
	if err != nil {
		return "", database.TokenIssue{}, err
	}
	id, err := uuidV7()
	if err != nil {
		return "", database.TokenIssue{}, err
	}
	raw := "own_" + part
	hash := sha256.Sum256([]byte(raw))
	encrypted, err := encryptToken(key, raw)
	if err != nil {
		return "", database.TokenIssue{}, err
	}
	return raw, database.TokenIssue{ID: id, OwnerID: ownerID, Kind: kind, Name: name, Hash: hex.EncodeToString(hash[:]), Prefix: raw[:12], Last4: raw[len(raw)-4:], Encrypted: encrypted, CreatedAt: time.Now().Unix(), ExpiresAt: expiresAt}, nil
}

func tokenSummaryJSON(t database.TokenSummary) map[string]any {
	status := "active"
	now := time.Now().Unix()
	if t.RevokedAt != nil {
		status = "revoked"
	} else if t.ExpiresAt != nil && *t.ExpiresAt <= now {
		status = "expired"
	}
	masked := "own_..." + t.Last4
	return map[string]any{"id": t.ID, "name": t.Name, "kind": t.Kind, "token_masked": masked, "created_at": time.Unix(t.CreatedAt, 0).UTC().Format(time.RFC3339), "last_used_at": formatTokenTime(t.LastUsedAt), "expires_at": formatTokenTime(t.ExpiresAt), "status": status}
}
func formatTokenTime(value *int64) any {
	if value == nil {
		return nil
	}
	return time.Unix(*value, 0).UTC().Format(time.RFC3339)
}
func tokenDBError(w http.ResponseWriter, err error) {
	switch err {
	case database.ErrTokenNotFound, database.ErrOwnerNotFound:
		respondError(w, http.StatusNotFound, "Token not found")
	case database.ErrTokenLimit:
		respondTokenAPIError(w, http.StatusConflict, "CONFLICT", "Maximum active linked tokens reached")
	case database.ErrTokenNameConflict:
		respondTokenAPIError(w, http.StatusConflict, "CONFLICT", "A token with this name already exists")
	default:
		respondError(w, http.StatusInternalServerError, "Token operation failed")
	}
}
func respondTokenAPIError(w http.ResponseWriter, status int, code, message string) {
	w.Header().Set("Cache-Control", "no-store")
	respondJSON(w, status, APIErrorResponse{OK: false, Error: code, Message: apiLocalizedMessage(w, apiErrorMessageKey(status))})
}

func (s *Server) createLinkedTokenAPI(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	identity, ok := requirePrimaryAPIToken(w, r, s, false)
	if !ok {
		return
	}
	var body struct {
		Name      string  `json:"name"`
		Expires   *string `json:"expires"`
		ExpiresOn *string `json:"expires_on"`
	}
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&body); err != nil {
		respondTokenAPIError(w, http.StatusBadRequest, "VALIDATION_FAILED", "Invalid token request")
		return
	}
	name := strings.TrimSpace(body.Name)
	if len([]rune(name)) < 1 || len([]rune(name)) > 64 || body.Expires != nil && body.ExpiresOn != nil {
		respondTokenAPIError(w, http.StatusBadRequest, "VALIDATION_FAILED", "Token name or expiry is invalid")
		return
	}
	expires, err := parseTokenExpiry(body.Expires, body.ExpiresOn)
	if err != nil {
		respondTokenAPIError(w, http.StatusBadRequest, "VALIDATION_FAILED", "Token expiry is invalid")
		return
	}
	key, err := encryptionKey(s.config.Values)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "Token encryption is unavailable")
		return
	}
	raw, issue, err := newTokenIssue(key, identity.OwnerID, "linked", &name, expires)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "Unable to create linked token")
		return
	}
	if err = s.db.CreateLinkedToken(r.Context(), issue, tokenMaxLinked(s), "api"); err != nil {
		tokenDBError(w, err)
		return
	}
	entry := database.TokenSummary{ID: issue.ID, Kind: "linked", Name: &name, Prefix: issue.Prefix, Last4: issue.Last4, CreatedAt: issue.CreatedAt, ExpiresAt: expires}
	data := tokenSummaryJSON(entry)
	data["linked_token"] = raw
	respondJSON(w, http.StatusCreated, APIResponse{OK: true, Data: data})
}

func (s *Server) revealLinkedTokenAPI(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	identity, ok := requirePrimaryAPIToken(w, r, s, true)
	if !ok {
		return
	}
	id := chi.URLParam(r, "id")
	summary, encrypted, err := s.db.RevealToken(r.Context(), identity.OwnerID, id, "linked", "api")
	if err != nil {
		tokenDBError(w, err)
		return
	}
	if summary.Kind != "linked" {
		respondError(w, http.StatusNotFound, "Token not found")
		return
	}
	key, err := encryptionKey(s.config.Values)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "Token decryption is unavailable")
		return
	}
	raw, err := DecryptStoredToken(r.Context(), s.db, summary.ID, encrypted, key)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "Token decryption failed")
		return
	}
	data := tokenSummaryJSON(summary)
	data["linked_token"] = raw
	respondJSON(w, http.StatusOK, APIResponse{OK: true, Data: data})
}

func (s *Server) rotateLinkedTokenAPI(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	identity, ok := requirePrimaryAPIToken(w, r, s, true)
	if !ok {
		return
	}
	id := chi.URLParam(r, "id")
	entries, err := s.db.ListOwnerTokens(r.Context(), identity.OwnerID)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "Unable to read token")
		return
	}
	var current *database.TokenSummary
	for i := range entries {
		if entries[i].ID == id && entries[i].Kind == "linked" {
			current = &entries[i]
			break
		}
	}
	if current == nil || current.RevokedAt != nil {
		respondError(w, http.StatusNotFound, "Token not found")
		return
	}
	key, err := encryptionKey(s.config.Values)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "Token encryption is unavailable")
		return
	}
	raw, issue, err := newTokenIssue(key, identity.OwnerID, "linked", current.Name, current.ExpiresAt)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "Unable to rotate token")
		return
	}
	issue.ID = id
	expectedHash, err := s.db.TokenHash(r.Context(), identity.OwnerID, id)
	if err != nil {
		tokenDBError(w, err)
		return
	}
	if err = s.db.RotateToken(r.Context(), identity.OwnerID, id, issue, expectedHash, "api"); err != nil {
		tokenDBError(w, err)
		return
	}
	entry := *current
	entry.Prefix = issue.Prefix
	entry.Last4 = issue.Last4
	respond := tokenSummaryJSON(entry)
	respond["linked_token"] = raw
	respondJSON(w, http.StatusOK, APIResponse{OK: true, Data: respond})
}

func (s *Server) updateLinkedTokenAPI(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	identity, ok := requirePrimaryAPIToken(w, r, s, false)
	if !ok {
		return
	}
	var body struct {
		Name      *string `json:"name"`
		Expires   *string `json:"expires"`
		ExpiresOn *string `json:"expires_on"`
	}
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&body); err != nil {
		respondTokenAPIError(w, http.StatusBadRequest, "VALIDATION_FAILED", "Invalid token update")
		return
	}
	if body.Name == nil && body.Expires == nil && body.ExpiresOn == nil || body.Expires != nil && body.ExpiresOn != nil {
		respondTokenAPIError(w, http.StatusBadRequest, "VALIDATION_FAILED", "Token update is invalid")
		return
	}
	var name *string
	if body.Name != nil {
		normalized := strings.TrimSpace(*body.Name)
		if len([]rune(normalized)) < 1 || len([]rune(normalized)) > 64 {
			respondTokenAPIError(w, http.StatusBadRequest, "VALIDATION_FAILED", "Token name is invalid")
			return
		}
		name = &normalized
	}
	var expiry **int64
	if body.Expires != nil || body.ExpiresOn != nil {
		value, err := parseTokenExpiry(body.Expires, body.ExpiresOn)
		if err != nil {
			respondTokenAPIError(w, http.StatusBadRequest, "VALIDATION_FAILED", "Token expiry is invalid")
			return
		}
		expiry = &value
	}
	if err := s.db.UpdateLinkedToken(r.Context(), identity.OwnerID, chi.URLParam(r, "id"), name, expiry); err != nil {
		tokenDBError(w, err)
		return
	}
	entries, err := s.db.ListOwnerTokens(r.Context(), identity.OwnerID)
	if err != nil {
		respondError(w, http.StatusInternalServerError, "Unable to list tokens")
		return
	}
	for _, entry := range entries {
		if entry.ID == chi.URLParam(r, "id") && entry.Kind == "linked" {
			respondJSON(w, http.StatusOK, APIResponse{OK: true, Data: tokenSummaryJSON(entry)})
			return
		}
	}
	respondError(w, http.StatusNotFound, "Token not found")
}

func (s *Server) revokeLinkedTokenAPI(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	identity, ok := requirePrimaryAPIToken(w, r, s, false)
	if !ok {
		return
	}
	id := chi.URLParam(r, "id")
	if err := s.db.RevokeLinkedToken(r.Context(), identity.OwnerID, id, "owner_action", "api"); err != nil {
		tokenDBError(w, err)
		return
	}
	respondJSON(w, http.StatusOK, APIResponse{OK: true, Data: map[string]string{"id": id, "status": "revoked"}})
}

func parseTokenExpiry(expires, expiresOn *string) (*int64, error) {
	if expires != nil && expiresOn != nil {
		return nil, fmt.Errorf("expiry forms are mutually exclusive")
	}
	now := time.Now().UTC()
	if expiresOn != nil {
		date, err := time.Parse("2006-01-02", *expiresOn)
		if err != nil {
			return nil, err
		}
		today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
		if date.Before(today) {
			return nil, fmt.Errorf("expiry date is in the past")
		}
		value := date.AddDate(0, 0, 1).Unix()
		return &value, nil
	}
	if expires == nil || *expires == "never" {
		return nil, nil
	}
	var end time.Time
	switch *expires {
	case "7d":
		end = now.Add(7 * 24 * time.Hour)
	case "30d":
		end = now.Add(30 * 24 * time.Hour)
	case "90d":
		end = now.Add(90 * 24 * time.Hour)
	case "1y":
		end = now.AddDate(1, 0, 0)
	default:
		return nil, fmt.Errorf("unsupported expiry")
	}
	value := end.Unix()
	return &value, nil
}
