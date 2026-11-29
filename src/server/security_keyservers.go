package server

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/ProtonMail/go-crypto/openpgp"
	"github.com/apimgr/timezones/src/database"
)

type keyserverAttempt struct {
	Attempts  int       `json:"attempts"`
	Next      time.Time `json:"next_attempt,omitempty"`
	Published string    `json:"published_at,omitempty"`
	Final     bool      `json:"final,omitempty"`
}

type keyserverState struct {
	Fingerprint string                      `json:"fingerprint"`
	Servers     map[string]keyserverAttempt `json:"servers"`
}

// PublishSecurityPGPKey submits the current public key and persists retry state.
func (s *Server) PublishSecurityPGPKey(ctx context.Context, force bool) error {
	if s.db == nil {
		return errors.New("security report database is unavailable")
	}
	public, err := s.ExportSecurityPGPPublicKey()
	if err != nil {
		return err
	}
	ring, err := openpgp.ReadArmoredKeyRing(bytes.NewReader(public))
	if err != nil || len(ring) != 1 {
		return errors.New("invalid active PGP public key")
	}
	fingerprint := strings.ToUpper(fmt.Sprintf("%X", ring[0].PrimaryKey.Fingerprint))
	configured := securityKeyservers(s.config.Values)
	if len(configured) == 0 {
		return nil
	}
	statePath := filepath.Join(s.securityPGPDirectory(), "keyservers.state")
	state := keyserverState{Fingerprint: fingerprint, Servers: map[string]keyserverAttempt{}}
	if data, err := readSecurityPGPFile(statePath, 1<<20); err == nil {
		_ = json.Unmarshal(data, &state)
		if state.Fingerprint != fingerprint {
			state = keyserverState{Fingerprint: fingerprint, Servers: map[string]keyserverAttempt{}}
		}
		if state.Servers == nil {
			state.Servers = map[string]keyserverAttempt{}
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	for _, host := range configured {
		prior := state.Servers[host]
		if prior.Published != "" || prior.Final || prior.Attempts >= 8 || !force && !prior.Next.IsZero() && time.Now().Before(prior.Next) {
			continue
		}
		status, publishErr := s.submitPGPKey(ctx, host, public)
		if publishErr == nil && status == http.StatusOK {
			prior.Published = time.Now().UTC().Format(time.RFC3339)
			prior.Next = time.Time{}
		} else if publishErr != nil || status == 429 || status >= 500 {
			prior.Attempts++
			if prior.Attempts < 8 {
				delay := time.Minute * time.Duration(1<<(prior.Attempts-1))
				if delay > 6*time.Hour {
					delay = 6 * time.Hour
				}
				prior.Next = time.Now().Add(delay).UTC()
			} else {
				prior.Final = true
			}
		} else {
			prior.Attempts++
			prior.Final = true
		}
		state.Servers[host] = prior
	}
	if err := writeSecurityPGPFile(statePath, mustJSON(state), 0600); err != nil {
		return err
	}
	published := make(map[string]string)
	for host, attempt := range state.Servers {
		if attempt.Published != "" {
			published[host] = attempt.Published
		}
	}
	encoded, _ := json.Marshal(published)
	metadata, err := s.db.GetSecurityPGPMetadata(ctx)
	if errors.Is(err, database.ErrSecurityPGPMetadataUnavailable) {
		_, created, expires, keyErr := s.SecurityPGPKeyInfo()
		if keyErr != nil {
			return keyErr
		}
		metadata = database.SecurityPGPMetadata{Fingerprint: fingerprint, CreatedAt: created, ExpiresAt: expires}
	} else if err != nil {
		return err
	}
	metadata.KeyserversPublished = string(encoded)
	return s.db.SetSecurityPGPMetadata(ctx, metadata)
}

func (s *Server) submitPGPKey(ctx context.Context, host string, armored []byte) (int, error) {
	if strings.ContainsAny(host, "/\\:@") || host == "" {
		return 0, errors.New("invalid keyserver hostname")
	}
	ips, err := net.LookupIP(host)
	if err != nil {
		return 0, err
	}
	if len(ips) == 0 {
		return 0, errors.New("keyserver hostname has no addresses")
	}
	for _, ip := range ips {
		if !ip.IsGlobalUnicast() || ip.IsPrivate() || ip.IsLoopback() || ip.IsLinkLocalUnicast() || ip.IsUnspecified() {
			return 0, errors.New("keyserver resolves to a non-public address")
		}
	}
	var endpoint string
	var body io.Reader
	contentType := "application/x-www-form-urlencoded"
	if host == "keys.openpgp.org" {
		endpoint = "https://keys.openpgp.org/vks/v1/upload"
		encoded, _ := json.Marshal(map[string]string{"keytext": string(armored)})
		body = bytes.NewReader(encoded)
		contentType = "application/json"
	} else {
		endpoint = "https://" + host + "/pks/add"
		body = strings.NewReader("keytext=" + url.QueryEscape(string(armored)))
	}
	transport := &http.Transport{TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS12}, DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
		_, port, e := net.SplitHostPort(address)
		if e != nil {
			return nil, e
		}
		for _, ip := range ips {
			c, e := (&net.Dialer{Timeout: 10 * time.Second}).DialContext(ctx, network, net.JoinHostPort(ip.String(), port))
			if e == nil {
				return c, nil
			}
		}
		return nil, errors.New("unable to connect to keyserver")
	}}
	client := &http.Client{Transport: transport, Timeout: 20 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, body)
	if err != nil {
		return 0, err
	}
	request.Header.Set("Content-Type", contentType)
	response, err := client.Do(request)
	if err != nil {
		return 0, err
	}
	defer response.Body.Close()
	payload, _ := io.ReadAll(io.LimitReader(response.Body, 1<<16))
	if host == "keys.openpgp.org" && response.StatusCode == http.StatusOK {
		var result struct {
			Fingerprint string `json:"key_fpr"`
			Status      string `json:"status"`
		}
		expected := fmt.Sprintf("%X", ringFingerprint(armored))
		if json.Unmarshal(payload, &result) != nil || strings.ToUpper(strings.ReplaceAll(result.Fingerprint, " ", "")) != expected || result.Status == "" {
			return 0, errors.New("keyserver returned an invalid VKS response")
		}
	}
	return response.StatusCode, nil
}

func securityKeyservers(values map[string]any) []string {
	var current any = values
	for _, key := range []string{"web", "security", "keyservers"} {
		m, ok := current.(map[string]any)
		if !ok {
			return nil
		}
		current = m[key]
	}
	var result []string
	switch entries := current.(type) {
	case []any:
		for _, entry := range entries {
			if host, ok := entry.(string); ok && strings.TrimSpace(host) != "" {
				result = append(result, strings.ToLower(strings.TrimSpace(host)))
			}
		}
	case []string:
		for _, host := range entries {
			if strings.TrimSpace(host) != "" {
				result = append(result, strings.ToLower(strings.TrimSpace(host)))
			}
		}
	}
	return result
}

func mustJSON(value any) []byte { result, _ := json.Marshal(value); return result }

func ringFingerprint(armored []byte) []byte {
	ring, err := openpgp.ReadArmoredKeyRing(bytes.NewReader(armored))
	if err != nil || len(ring) != 1 {
		return nil
	}
	return ring[0].PrimaryKey.Fingerprint[:]
}

// RetrySecurityPGPKeyservers retries only entries whose durable backoff has expired.
func (s *Server) RetrySecurityPGPKeyservers(ctx context.Context) error {
	return s.PublishSecurityPGPKey(ctx, false)
}
