package server

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/mail"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/ProtonMail/go-crypto/openpgp"
	"github.com/ProtonMail/go-crypto/openpgp/armor"
	"github.com/ProtonMail/go-crypto/openpgp/packet"
	"github.com/apimgr/timezones/src/paths"
	"golang.org/x/crypto/hkdf"
)

const securityPGPKeyMaxBytes = 1 << 20

var securityPGPKeypairMu sync.Mutex

func (s *Server) securityConfigDirectory() string {
	if strings.TrimSpace(s.configDir) != "" {
		return filepath.Clean(s.configDir)
	}
	return paths.GetConfigDir(paths.ProjectName)
}

func (s *Server) securityPGPDirectory() string {
	return filepath.Join(s.securityConfigDirectory(), "security")
}

func (s *Server) securityPGPPaths() (string, string) {
	directory := s.securityPGPDirectory()
	return filepath.Join(directory, "pgp.pub.asc"), filepath.Join(directory, "pgp.priv.asc.enc")
}

func (s *Server) securityPGPInstallationKey() ([]byte, error) {
	secret, err := s.installationSecret()
	if err != nil {
		return nil, err
	}
	defer clear(secret)
	return deriveSecurityPGPKey(secret)
}

func deriveSecurityPGPKey(secret []byte) ([]byte, error) {
	key := make([]byte, 32)
	reader := hkdf.New(sha256.New, secret, nil, []byte("timezones/security/pgp-private-key/v1"))
	if _, err := io.ReadFull(reader, key); err != nil {
		clear(key)
		return nil, err
	}
	return key, nil
}

func (s *Server) encryptPGPPrivateKey(plaintext []byte) ([]byte, error) {
	key, err := s.securityPGPInstallationKey()
	if err != nil {
		return nil, err
	}
	sealed, err := encryptSecurityValue(key, plaintext)
	if err != nil {
		return nil, err
	}
	return []byte("enc:v1:" + base64.RawStdEncoding.EncodeToString(sealed)), nil
}

func (s *Server) decryptPGPPrivateKey(ciphertext []byte) ([]byte, error) {
	const prefix = "enc:v1:"
	value := strings.TrimSpace(string(ciphertext))
	if !strings.HasPrefix(value, prefix) {
		return nil, errors.New("unsupported PGP private key envelope")
	}
	sealed, err := base64.RawStdEncoding.DecodeString(strings.TrimPrefix(value, prefix))
	if err != nil {
		return nil, errors.New("invalid PGP private key envelope")
	}
	keys, err := s.installationSecretCandidates(time.Now().UTC())
	if err != nil {
		return nil, err
	}
	defer func() {
		for _, secret := range keys {
			clear(secret)
		}
	}()
	for _, secret := range keys {
		key, keyErr := deriveSecurityPGPKey(secret)
		if keyErr != nil {
			continue
		}
		block, cipherErr := aes.NewCipher(key)
		clear(key)
		if cipherErr != nil {
			continue
		}
		aead, cipherErr := cipher.NewGCM(block)
		if cipherErr != nil || len(sealed) < aead.NonceSize() {
			continue
		}
		plaintext, openErr := aead.Open(nil, sealed[:aead.NonceSize()], sealed[aead.NonceSize():], nil)
		if openErr == nil {
			return plaintext, nil
		}
	}
	return nil, errors.New("PGP private key envelope cannot be decrypted")
}

// GenerateSecurityPGPKeypair creates and stores the project reporting key.
// It is intended for the authenticated maintenance command, never an HTTP route.
func (s *Server) GenerateSecurityPGPKeypair() error {
	securityPGPKeypairMu.Lock()
	defer securityPGPKeypairMu.Unlock()
	publicPath, privatePath := s.securityPGPPaths()
	if _, err := os.Stat(publicPath); err == nil {
		return errors.New("security PGP keypair already exists")
	}
	if _, err := os.Stat(privatePath); err == nil {
		return errors.New("security PGP keypair already exists")
	}
	email := strings.TrimSpace(configStringAt(s.config.Values, "server", "contact", "security", "email"))
	if strings.Contains(email, "{fqdn}") {
		host := strings.TrimSpace(configStringAt(s.config.Values, "server", "fqdn"))
		if host == "" {
			host = "localhost"
		}
		email = strings.ReplaceAll(email, "{fqdn}", host)
	}
	if parsed, err := mail.ParseAddress(email); err != nil || parsed.Address != email {
		return errors.New("a valid server.contact.security.email is required to generate the reporting key")
	}
	name := strings.TrimSpace(configStringAt(s.config.Values, "server", "branding", "title"))
	if name == "" {
		name = "Timezones API"
	}
	entity, err := openpgp.NewEntity(name+" Security", "", email, &packet.Config{Algorithm: packet.PubKeyAlgoEdDSA, Curve: packet.Curve25519, KeyLifetimeSecs: uint32((2 * 365 * 24 * time.Hour) / time.Second)})
	if err != nil {
		return fmt.Errorf("generate security PGP keypair: %w", err)
	}
	public := new(bytes.Buffer)
	publicArmor, err := armor.Encode(public, openpgp.PublicKeyType, nil)
	if err != nil {
		return err
	}
	if err := entity.Serialize(publicArmor); err != nil {
		return err
	}
	if err := publicArmor.Close(); err != nil {
		return err
	}
	private := new(bytes.Buffer)
	privateArmor, err := armor.Encode(private, openpgp.PrivateKeyType, nil)
	if err != nil {
		return err
	}
	if err := entity.SerializePrivate(privateArmor, nil); err != nil {
		return err
	}
	if err := privateArmor.Close(); err != nil {
		return err
	}
	encryptedPrivate, err := s.encryptPGPPrivateKey(private.Bytes())
	if err != nil {
		return err
	}
	if err := s.storeSecurityPGPFiles(public.Bytes(), encryptedPrivate); err != nil {
		return err
	}
	return nil
}

func (s *Server) storeSecurityPGPFiles(public, private []byte) error {
	directory := s.securityPGPDirectory()
	if err := os.MkdirAll(directory, 0700); err != nil {
		return err
	}
	if err := os.Chmod(directory, 0700); err != nil {
		return err
	}
	publicPath, privatePath := s.securityPGPPaths()
	if err := writeSecurityPGPFile(privatePath, private, 0600); err != nil {
		return err
	}
	if err := writeSecurityPGPFile(publicPath, public, 0644); err != nil {
		_ = os.Remove(privatePath)
		return err
	}
	return nil
}

func writeSecurityPGPFile(path string, contents []byte, mode os.FileMode) error {
	temporary, err := os.CreateTemp(filepath.Dir(path), ".pgp-key-*")
	if err != nil {
		return err
	}
	temporaryPath := temporary.Name()
	defer os.Remove(temporaryPath)
	if err := temporary.Chmod(mode); err != nil {
		_ = temporary.Close()
		return err
	}
	if _, err := temporary.Write(contents); err != nil {
		_ = temporary.Close()
		return err
	}
	if err := temporary.Sync(); err != nil {
		_ = temporary.Close()
		return err
	}
	if err := temporary.Close(); err != nil {
		return err
	}
	return os.Rename(temporaryPath, path)
}

func readSecurityPGPFile(path string, maximum int64) ([]byte, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > maximum {
		return nil, errors.New("invalid security PGP key file")
	}
	return io.ReadAll(io.LimitReader(file, maximum+1))
}

func (s *Server) loadSecurityPGPKeypair() (*openpgp.Entity, []byte, error) {
	publicPath, privatePath := s.securityPGPPaths()
	public, err := readSecurityPGPFile(publicPath, securityPGPKeyMaxBytes)
	if err != nil {
		return nil, nil, err
	}
	privateEnvelope, err := readSecurityPGPFile(privatePath, securityPGPKeyMaxBytes)
	if err != nil {
		return nil, nil, err
	}
	private, err := s.decryptPGPPrivateKey(privateEnvelope)
	if err != nil {
		return nil, nil, err
	}
	publicRing, err := openpgp.ReadArmoredKeyRing(bytes.NewReader(public))
	if err != nil || len(publicRing) != 1 {
		return nil, nil, errors.New("invalid security PGP public key")
	}
	privateRing, err := openpgp.ReadArmoredKeyRing(bytes.NewReader(private))
	if err != nil || len(privateRing) != 1 {
		return nil, nil, errors.New("invalid security PGP private key")
	}
	publicFingerprint := publicRing[0].PrimaryKey.Fingerprint
	privateFingerprint := privateRing[0].PrimaryKey.Fingerprint
	if !bytes.Equal(publicFingerprint[:], privateFingerprint[:]) {
		return nil, nil, errors.New("security PGP public/private key mismatch")
	}
	if privateRing[0].Revoked(time.Now()) {
		return nil, nil, errors.New("security PGP key is revoked")
	}
	if _, ok := privateRing[0].SigningKey(time.Now()); !ok {
		return nil, nil, errors.New("security PGP key has no current signing key")
	}
	if _, ok := privateRing[0].EncryptionKey(time.Now()); !ok {
		return nil, nil, errors.New("security PGP key has no current encryption key")
	}
	return privateRing[0], public, nil
}

// VerifySecurityPGPKeypair checks the restored public/private files and their
// installation-secret encryption without exposing either key.
func (s *Server) VerifySecurityPGPKeypair() error {
	_, _, err := s.loadSecurityPGPKeypair()
	return err
}

func (s *Server) securityPGPPublicKey() ([]byte, string, bool) {
	entity, contents, err := s.loadSecurityPGPKeypair()
	if err != nil {
		return nil, "", false
	}
	fingerprint := strings.ToUpper(hex.EncodeToString(entity.PrimaryKey.Fingerprint[:]))
	return contents, fingerprint, true
}

func (s *Server) handlePGPPublicKey(w http.ResponseWriter, _ *http.Request) {
	contents, _, available := s.securityPGPPublicKey()
	if !available {
		http.NotFound(w, nil)
		return
	}
	w.Header().Set("Content-Type", "application/pgp-keys")
	w.Header().Set("Cache-Control", "public, max-age=3600")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	_, _ = w.Write(contents)
}

func encryptSecurityPGP(recipient *openpgp.Entity, signer *openpgp.Entity, plaintext []byte) ([]byte, error) {
	buffer := new(bytes.Buffer)
	armored, err := armor.Encode(buffer, "PGP MESSAGE", nil)
	if err != nil {
		return nil, err
	}
	message, err := openpgp.Encrypt(armored, []*openpgp.Entity{recipient}, signer, &openpgp.FileHints{IsBinary: false, FileName: ""}, nil)
	if err != nil {
		_ = armored.Close()
		return nil, err
	}
	if _, err := message.Write(plaintext); err != nil {
		_ = message.Close()
		_ = armored.Close()
		return nil, err
	}
	if err := message.Close(); err != nil {
		_ = armored.Close()
		return nil, err
	}
	if err := armored.Close(); err != nil {
		return nil, err
	}
	return buffer.Bytes(), nil
}

func parseResearcherPGP(value string) (*openpgp.Entity, error) {
	value = strings.TrimSpace(value)
	if strings.HasPrefix(strings.ToLower(value), "https://") {
		fetched, err := fetchResearcherPGP(value)
		if err != nil {
			return nil, err
		}
		value = fetched
	}
	ring, err := openpgp.ReadArmoredKeyRing(strings.NewReader(value))
	if err != nil || len(ring) != 1 {
		return nil, errors.New("invalid researcher PGP public key")
	}
	if ring[0].Revoked(time.Now()) {
		return nil, errors.New("researcher PGP key is revoked")
	}
	if _, ok := ring[0].EncryptionKey(time.Now()); !ok {
		return nil, errors.New("researcher PGP key cannot encrypt")
	}
	return ring[0], nil
}

func fetchResearcherPGP(rawURL string) (string, error) {
	parsed, err := url.Parse(rawURL)
	if err != nil || parsed.Scheme != "https" || parsed.Host == "" || parsed.User != nil || parsed.Port() != "" && parsed.Port() != "443" {
		return "", errors.New("invalid researcher PGP key URL")
	}
	client := &http.Client{
		Timeout: 5 * time.Second,
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
				dialer := &net.Dialer{Timeout: 5 * time.Second}
				connection, dialErr := dialer.DialContext(ctx, network, address)
				if dialErr != nil {
					return nil, dialErr
				}
				remote, ok := connection.RemoteAddr().(*net.TCPAddr)
				if !ok || !isPublicPGPAddress(remote.IP) {
					_ = connection.Close()
					return nil, errors.New("researcher PGP key host is not public")
				}
				return connection, nil
			},
		},
		CheckRedirect: func(request *http.Request, previous []*http.Request) error {
			if len(previous) >= 3 || request.URL.Scheme != "https" || request.URL.User != nil {
				return errors.New("researcher PGP key redirect rejected")
			}
			return validatePublicKeyHost(request.Context(), request.URL.Hostname())
		},
	}
	if err := validatePublicKeyHost(context.Background(), parsed.Hostname()); err != nil {
		return "", err
	}
	request, err := http.NewRequest(http.MethodGet, parsed.String(), nil)
	if err != nil {
		return "", err
	}
	response, err := client.Do(request)
	if err != nil {
		return "", err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return "", errors.New("researcher PGP key URL returned an error")
	}
	contents, err := io.ReadAll(io.LimitReader(response.Body, 16385))
	if err != nil || len(contents) > 16384 {
		return "", errors.New("researcher PGP key is too large")
	}
	return string(contents), nil
}

func validatePublicKeyHost(ctx context.Context, hostname string) error {
	if address := net.ParseIP(hostname); address != nil {
		if !address.IsGlobalUnicast() || address.IsPrivate() || address.IsLoopback() || address.IsLinkLocalUnicast() {
			return errors.New("researcher PGP key host is not public")
		}
		return nil
	}
	lookupContext, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	addresses, err := net.DefaultResolver.LookupIPAddr(lookupContext, hostname)
	if err != nil || len(addresses) == 0 {
		return errors.New("researcher PGP key host could not be resolved")
	}
	for _, resolved := range addresses {
		if !isPublicPGPAddress(resolved.IP) {
			return errors.New("researcher PGP key host is not public")
		}
	}
	return nil
}

func isPublicPGPAddress(address net.IP) bool {
	if address == nil || !address.IsGlobalUnicast() || address.IsPrivate() || address.IsLoopback() || address.IsLinkLocalUnicast() {
		return false
	}
	_, shared, _ := net.ParseCIDR("100.64.0.0/10")
	return !shared.Contains(address)
}

func (s *Server) securityPGPAvailable() bool {
	_, _, available := s.securityPGPPublicKey()
	return available
}

// LockSecurityPGPKeypair serializes report persistence with maintenance key changes.
// Callers must invoke the returned unlock function on every exit path.
func (s *Server) LockSecurityPGPKeypair() func() {
	securityPGPKeypairMu.Lock()
	return securityPGPKeypairMu.Unlock
}
