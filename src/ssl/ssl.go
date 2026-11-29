package ssl

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/acme/autocert"
)

// Config holds SSL/TLS configuration
type Config struct {
	Enabled     bool
	CertPath    string
	CertFile    string
	KeyFile     string
	ConfigDir   string
	FQDN        string
	MinVersion  string
	LetsEncrypt LetsEncryptConfig
}

// LetsEncryptConfig holds Let's Encrypt settings
type LetsEncryptConfig struct {
	Enabled         bool
	Email           string
	Challenge       string // http-01, tls-alpn-01, dns-01
	DNSProviderType string
	DNSProviderKey  string
	RFC2136Server   string
	RFC2136Name     string
	RFC2136Algo     string
}

// Manager handles SSL/TLS certificates
type Manager struct {
	config      Config
	certManager *autocert.Manager
	mu          sync.RWMutex
}

// NewManager creates a new SSL manager
func NewManager(cfg Config) *Manager {
	return &Manager{
		config: cfg,
	}
}

// GetTLSConfig returns TLS configuration for the server
func (m *Manager) GetTLSConfig(domains []string) (*tls.Config, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if !m.config.Enabled {
		return nil, nil
	}

	if m.config.FQDN != "" {
		domains = append([]string{m.config.FQDN}, domains...)
	}
	if m.config.CertFile != "" || m.config.KeyFile != "" {
		if m.config.CertFile == "" || m.config.KeyFile == "" {
			return nil, fmt.Errorf("both server.ssl.cert and server.ssl.key must be configured")
		}
		return m.loadCertificate(m.config.CertFile, m.config.KeyFile, domains)
	}
	// Check for existing certificates first (e.g., from certbot).
	if cert, key := m.findExistingCerts(domains); cert != "" && key != "" {
		log.Printf("Using existing certificate: %s", cert)
		return m.loadCertificate(cert, key, domains)
	}

	// Use Let's Encrypt if enabled
	if m.config.LetsEncrypt.Enabled {
		return m.getLetsEncryptTLSConfig(domains)
	}

	// Check for manual certificates
	if cert, key := m.findManualCerts(domains); cert != "" && key != "" {
		log.Printf("Using manual certificate: %s", cert)
		return m.loadCertificate(cert, key, domains)
	}

	return nil, fmt.Errorf("no certificates available and Let's Encrypt not enabled")
}

func (m *Manager) loadCertificate(certPath, keyPath string, domains []string) (*tls.Config, error) {
	cert, err := tls.LoadX509KeyPair(certPath, keyPath)
	if err != nil {
		return nil, fmt.Errorf("failed to load certificate: %w", err)
	}
	if len(cert.Certificate) == 0 {
		return nil, fmt.Errorf("certificate %s contains no certificates", certPath)
	}
	leaf, err := x509.ParseCertificate(cert.Certificate[0])
	if err != nil {
		return nil, fmt.Errorf("parse certificate %s: %w", certPath, err)
	}
	now := time.Now()
	if now.Before(leaf.NotBefore) || !now.Before(leaf.NotAfter) {
		return nil, fmt.Errorf("certificate %s is not currently valid", certPath)
	}
	for _, domain := range domains {
		if domain != "" && net.ParseIP(domain) == nil {
			if err := leaf.VerifyHostname(domain); err != nil {
				return nil, fmt.Errorf("certificate %s does not match configured FQDN %q", certPath, domain)
			}
		}
	}
	version := uint16(tls.VersionTLS12)
	if strings.EqualFold(m.config.MinVersion, "TLS1.3") {
		version = tls.VersionTLS13
	}
	return &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: version}, nil
}

// getLetsEncryptTLSConfig configures autocert for Let's Encrypt
func (m *Manager) getLetsEncryptTLSConfig(domains []string) (*tls.Config, error) {
	cacheRoot := m.config.ConfigDir
	if cacheRoot == "" {
		cacheRoot = m.config.CertPath
	}
	cacheDir := filepath.Join(cacheRoot, "ssl", "letsencrypt", "autocert")
	if err := os.MkdirAll(cacheDir, 0700); err != nil {
		return nil, fmt.Errorf("failed to create cert cache dir: %w", err)
	}

	m.certManager = &autocert.Manager{
		Prompt:     autocert.AcceptTOS,
		HostPolicy: autocert.HostWhitelist(domains...),
		Cache:      autocert.DirCache(cacheDir),
		Email:      m.config.LetsEncrypt.Email,
	}

	tlsConfig := m.certManager.TLSConfig()
	if strings.EqualFold(m.config.MinVersion, "TLS1.3") {
		tlsConfig.MinVersion = tls.VersionTLS13
	} else {
		tlsConfig.MinVersion = tls.VersionTLS12
	}
	return tlsConfig, nil
}

// GetHTTPHandler returns HTTP handler for ACME challenges
func (m *Manager) GetHTTPHandler(fallback http.Handler) http.Handler {
	if m.certManager != nil {
		return m.certManager.HTTPHandler(fallback)
	}
	return fallback
}

// RenewCertificates asks autocert to refresh managed certificates that have reached its renewal window.
func (m *Manager) RenewCertificates(ctx context.Context, domains []string) error {
	m.mu.RLock()
	manager := m.certManager
	m.mu.RUnlock()
	if manager == nil {
		return nil
	}
	for _, domain := range domains {
		if err := ctx.Err(); err != nil {
			return err
		}
		if strings.TrimSpace(domain) == "" {
			continue
		}
		if _, err := manager.GetCertificate(&tls.ClientHelloInfo{ServerName: domain}); err != nil {
			return fmt.Errorf("renew certificate for %s: %w", domain, err)
		}
	}
	return nil
}

// findExistingCerts looks for existing certificates (e.g., from certbot)
func (m *Manager) findExistingCerts(domains []string) (certPath, keyPath string) {
	cert := "/etc/letsencrypt/live/domain/fullchain.pem"
	key := "/etc/letsencrypt/live/domain/privkey.pem"
	if fileExists(cert) && fileExists(key) {
		return cert, key
	}
	// System certbot FQDN locations precede app-managed certificates.
	for _, domain := range domains {
		cert := filepath.Join("/etc/letsencrypt/live", domain, "fullchain.pem")
		key := filepath.Join("/etc/letsencrypt/live", domain, "privkey.pem")
		if fileExists(cert) && fileExists(key) {
			return cert, key
		}
	}
	for _, domain := range domains {
		if m.config.ConfigDir == "" {
			break
		}
		cert := filepath.Join(m.config.ConfigDir, "ssl", "letsencrypt", domain, "fullchain.pem")
		key := filepath.Join(m.config.ConfigDir, "ssl", "letsencrypt", domain, "privkey.pem")
		if fileExists(cert) && fileExists(key) {
			return cert, key
		}
	}
	for _, domain := range domains {
		if m.config.ConfigDir == "" {
			break
		}
		cert := filepath.Join(m.config.ConfigDir, "ssl", "local", domain, "cert.pem")
		key := filepath.Join(m.config.ConfigDir, "ssl", "local", domain, "key.pem")
		if fileExists(cert) && fileExists(key) {
			return cert, key
		}
	}
	return "", ""
}

// findManualCerts looks for manually placed certificates
func (m *Manager) findManualCerts(domains []string) (certPath, keyPath string) {
	// Check configured cert path
	if m.config.CertPath != "" {
		for _, domain := range domains {
			cert := filepath.Join(m.config.CertPath, domain+".crt")
			key := filepath.Join(m.config.CertPath, domain+".key")
			if fileExists(cert) && fileExists(key) {
				return cert, key
			}

			// Also try fullchain format
			cert = filepath.Join(m.config.CertPath, domain, "fullchain.pem")
			key = filepath.Join(m.config.CertPath, domain, "privkey.pem")
			if fileExists(cert) && fileExists(key) {
				return cert, key
			}
		}
	}
	return "", ""
}

// ChallengeServer handles ACME HTTP-01 challenges
type ChallengeServer struct {
	tokens map[string]string
	mu     sync.RWMutex
}

// NewChallengeServer creates a challenge server
func NewChallengeServer() *ChallengeServer {
	return &ChallengeServer{
		tokens: make(map[string]string),
	}
}

// SetToken sets a challenge token
func (cs *ChallengeServer) SetToken(token, auth string) {
	cs.mu.Lock()
	defer cs.mu.Unlock()
	cs.tokens[token] = auth
}

// ClearToken removes a challenge token
func (cs *ChallengeServer) ClearToken(token string) {
	cs.mu.Lock()
	defer cs.mu.Unlock()
	delete(cs.tokens, token)
}

// ServeHTTP handles ACME challenge requests
func (cs *ChallengeServer) ServeHTTP(w http.ResponseWriter, r *http.Request) bool {
	if !strings.HasPrefix(r.URL.Path, "/.well-known/acme-challenge/") {
		return false
	}

	token := strings.TrimPrefix(r.URL.Path, "/.well-known/acme-challenge/")
	cs.mu.RLock()
	auth, ok := cs.tokens[token]
	cs.mu.RUnlock()

	if !ok {
		http.NotFound(w, r)
		return true
	}

	w.Header().Set("Content-Type", "text/plain")
	_, _ = w.Write([]byte(auth))
	return true
}

// ParseChallenge parses challenge type from string
func ParseChallenge(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	switch s {
	case "http-01", "http01", "http":
		return "http-01"
	case "tls-alpn-01", "tlsalpn01", "tls-alpn", "tls":
		return "tls-alpn-01"
	case "dns-01", "dns01", "dns":
		return "dns-01"
	default:
		return "http-01"
	}
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}
