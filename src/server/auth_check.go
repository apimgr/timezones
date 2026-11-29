package server

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"net/http"
	"strings"

	"github.com/apimgr/timezones/src/database"
)

func (s *Server) handleAuthCheck(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		respondError(w, http.StatusMethodNotAllowed, "Only GET is supported")
		return
	}
	if !s.allowTokenStrict(w, r, tokenStrictKey(r, "")) {
		return
	}
	parts := strings.Fields(r.Header.Get("Authorization"))
	if len(parts) != 2 || !strings.EqualFold(parts[0], "Bearer") {
		s.authCheckUnauthorized(w)
		return
	}
	token := parts[1]
	operator := configStringAt(s.config.Values, "server", "token")
	operatorHash, providedHash := sha256.Sum256([]byte(operator)), sha256.Sum256([]byte(token))
	if operator != "" && subtle.ConstantTimeCompare(operatorHash[:], providedHash[:]) == 1 {
		respondJSON(w, http.StatusOK, APIResponse{OK: true, Data: map[string]string{"kind": "operator"}})
		return
	}
	if s.db == nil {
		respondError(w, http.StatusServiceUnavailable, "Persistent storage is unavailable")
		return
	}
	hash := sha256.Sum256([]byte(token))
	identity, err := s.db.CheckToken(r.Context(), hex.EncodeToString(hash[:]))
	if err != nil {
		if err != database.ErrTokenNotFound {
			respondError(w, http.StatusServiceUnavailable, "Credential storage is unavailable")
			return
		}
		s.authCheckUnauthorized(w)
		return
	}
	kind := "owner"
	if identity.Kind != "primary" && identity.Kind != "linked" {
		s.authCheckUnauthorized(w)
		return
	}
	respondJSON(w, http.StatusOK, APIResponse{OK: true, Data: map[string]string{"kind": kind}})
}

func (s *Server) authCheckUnauthorized(w http.ResponseWriter) {
	w.Header().Set("WWW-Authenticate", "Bearer")
	respondError(w, http.StatusUnauthorized, "A valid bearer token is required")
}
