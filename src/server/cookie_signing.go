package server

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/apimgr/timezones/src/database"
)

func (s *Server) signTokenViewValue(value string, expires time.Time) (string, error) {
	keys, err := s.cookieSigningKeys(time.Now().UTC())
	if err != nil || len(keys) == 0 {
		return "", errors.New("token view signing key is unavailable")
	}
	defer clearSecretKeys(keys)
	payload := "v1." + base64.RawURLEncoding.EncodeToString([]byte(value)) + "." + strconv.FormatInt(expires.Unix(), 10)
	mac := tokenViewMAC(keys[0], payload)
	return payload + "." + hex.EncodeToString(mac), nil
}

func (s *Server) verifyTokenViewValue(signed string, now time.Time) string {
	parts := strings.Split(signed, ".")
	if len(parts) != 4 || parts[0] != "v1" || len(parts[3]) != sha256.Size*2 {
		return ""
	}
	value, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil || len(value) == 0 {
		return ""
	}
	expires, err := strconv.ParseInt(parts[2], 10, 64)
	if err != nil || now.Unix() >= expires || expires-now.Unix() > 60 {
		return ""
	}
	provided, err := hex.DecodeString(parts[3])
	if err != nil {
		return ""
	}
	keys, err := s.cookieSigningKeys(now)
	if err != nil {
		return ""
	}
	defer clearSecretKeys(keys)
	payload := strings.Join(parts[:3], ".")
	for _, key := range keys {
		if hmac.Equal(provided, tokenViewMAC(key, payload)) {
			return string(value)
		}
	}
	return ""
}

func (s *Server) cookieSigningKeys(now time.Time) ([][]byte, error) {
	if s == nil || s.db == nil {
		return nil, errors.New("token view signing key storage is unavailable")
	}
	encoded, err := s.db.GetSecret(context.Background(), "cookie_signing_key")
	if err != nil {
		return nil, err
	}
	current, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil || len(current) != sha256.Size {
		clear(current)
		return nil, errors.New("stored token view signing key is invalid")
	}
	keys := [][]byte{current}
	previousText, err := s.db.GetSecret(context.Background(), "cookie_signing_key_previous")
	if errors.Is(err, database.ErrSecretNotFound) {
		return keys, nil
	}
	if err != nil {
		return keys, nil
	}
	untilText, err := s.db.GetSecret(context.Background(), "cookie_signing_key_previous_until")
	if err != nil {
		return keys, nil
	}
	until, err := time.Parse(time.RFC3339, untilText)
	if err != nil || !now.Before(until) {
		return keys, nil
	}
	previous, err := base64.StdEncoding.DecodeString(previousText)
	if err != nil || len(previous) != sha256.Size {
		clear(previous)
		return keys, nil
	}
	return append(keys, previous), nil
}

func tokenViewMAC(key []byte, payload string) []byte {
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write([]byte("timezones/token-view/v1\x00"))
	_, _ = mac.Write([]byte(payload))
	return mac.Sum(nil)
}

func clearSecretKeys(keys [][]byte) {
	for _, key := range keys {
		clear(key)
	}
}
