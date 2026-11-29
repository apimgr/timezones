package server

import (
	"bytes"
	"context"
	"errors"
	"io"
	"path/filepath"

	"fmt"
	"github.com/ProtonMail/go-crypto/openpgp/packet"
	"github.com/apimgr/timezones/src/database"
	"net/mail"
	"os"
	"strings"
	"time"

	"github.com/ProtonMail/go-crypto/openpgp"
	"github.com/ProtonMail/go-crypto/openpgp/armor"
)

// SecurityPGPKeyInfo reports the active public key fingerprint and validity dates.
func (s *Server) SecurityPGPKeyInfo() (fingerprint, createdAt, expiresAt string, err error) {
	entity, _, err := s.loadSecurityPGPKeypair()
	if err != nil {
		return "", "", "", err
	}
	created := entity.PrimaryKey.CreationTime.UTC()
	expires := created.AddDate(2, 0, 0)
	for _, identity := range entity.Identities {
		if identity != nil && identity.SelfSignature != nil && identity.SelfSignature.KeyLifetimeSecs != nil && *identity.SelfSignature.KeyLifetimeSecs > 0 {
			expires = created.Add(time.Duration(*identity.SelfSignature.KeyLifetimeSecs) * time.Second)
			break
		}
	}
	return strings.ToUpper(fmt.Sprintf("%X", entity.PrimaryKey.Fingerprint)), created.Format(time.RFC3339), expires.UTC().Format(time.RFC3339), nil
}

// ExportSecurityPGPPublicKey returns only the ASCII-armored public key.
func (s *Server) ExportSecurityPGPPublicKey() ([]byte, error) {
	contents, _, available := s.securityPGPPublicKey()
	if !available {
		return nil, errors.New("security PGP public key is unavailable")
	}
	return contents, nil
}

// ExportSecurityPGPPrivateKey decrypts the at-rest envelope for an authorized CLI export.
func (s *Server) ExportSecurityPGPPrivateKey() ([]byte, error) {
	_, privatePath := s.securityPGPPaths()
	envelope, err := readSecurityPGPFile(privatePath, securityPGPKeyMaxBytes)
	if err != nil {
		return nil, err
	}
	return s.decryptPGPPrivateKey(envelope)
}

// ImportSecurityPGPPrivateKey validates and stores an operator-provided armored keypair.
func (s *Server) ImportSecurityPGPPrivateKey(armoredPrivate []byte, allowIdentityMismatch bool) error {
	if len(armoredPrivate) == 0 || len(armoredPrivate) > securityPGPKeyMaxBytes {
		return errors.New("invalid security PGP private key file")
	}
	ring, err := openpgp.ReadArmoredKeyRing(bytes.NewReader(armoredPrivate))
	if err != nil || len(ring) != 1 || ring[0].PrivateKey == nil {
		return errors.New("invalid armored security PGP private key")
	}
	entity := ring[0]
	if entity.PrivateKey.Encrypted {
		return errors.New("encrypted PGP imports must be unlocked before import")
	}
	expected := strings.TrimSpace(configStringAt(s.config.Values, "server", "contact", "security", "email"))
	if strings.Contains(expected, "{fqdn}") {
		host := strings.TrimSpace(configStringAt(s.config.Values, "server", "fqdn"))
		if host == "" {
			host = "localhost"
		}
		expected = strings.ReplaceAll(expected, "{fqdn}", host)
	}
	if parsed, parseErr := mail.ParseAddress(expected); parseErr == nil {
		expected = parsed.Address
	}
	identityMatches := false
	for _, identity := range entity.Identities {
		if identity != nil && identity.UserId != nil && strings.EqualFold(strings.TrimSpace(identity.UserId.Email), expected) {
			identityMatches = true
			break
		}
	}
	if !identityMatches && !allowIdentityMismatch {
		return errors.New("PGP key identity does not match the configured security contact")
	}
	if entity.Revoked(time.Now()) {
		return errors.New("revoked PGP keys cannot be imported")
	}
	if _, ok := entity.SigningKey(time.Now()); !ok {
		return errors.New("PGP key has no valid signing key")
	}
	if _, ok := entity.EncryptionKey(time.Now()); !ok {
		return errors.New("PGP key has no valid encryption key")
	}
	publicBuffer := new(bytes.Buffer)
	publicArmor, err := armor.Encode(publicBuffer, openpgp.PublicKeyType, nil)
	if err != nil {
		return err
	}
	if err := entity.Serialize(publicArmor); err != nil {
		_ = publicArmor.Close()
		return err
	}
	if err := publicArmor.Close(); err != nil {
		return err
	}
	privateBuffer := new(bytes.Buffer)
	privateArmor, err := armor.Encode(privateBuffer, openpgp.PrivateKeyType, nil)
	if err != nil {
		return err
	}
	if err := entity.SerializePrivate(privateArmor, nil); err != nil {
		_ = privateArmor.Close()
		return err
	}
	if err := privateArmor.Close(); err != nil {
		return err
	}
	encryptedPrivate, err := s.encryptPGPPrivateKey(privateBuffer.Bytes())
	if err != nil {
		return err
	}
	securityPGPKeypairMu.Lock()
	defer securityPGPKeypairMu.Unlock()
	if _, err := os.Stat(s.securityPGPPathsPublic()); err == nil {
		return errors.New("security PGP keypair already exists; delete it before importing")
	}
	return s.storeSecurityPGPFiles(publicBuffer.Bytes(), encryptedPrivate)
}

// DeleteSecurityPGPKeypair removes both key files while preventing concurrent report writes.
func (s *Server) DeleteSecurityPGPKeypair() error {
	securityPGPKeypairMu.Lock()
	defer securityPGPKeypairMu.Unlock()
	publicPath, privatePath := s.securityPGPPaths()
	for _, path := range []string{publicPath, privatePath} {
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}

func (s *Server) securityPGPPathsPublic() string {
	publicPath, _ := s.securityPGPPaths()
	return publicPath
}

// certifySecurityPGPKey signs the new primary identity with the retiring key so
// recipients can verify the transition from the previously published key.
func certifySecurityPGPKey(entity, signer *openpgp.Entity) error {
	if entity == nil || signer == nil {
		return errors.New("both PGP keypairs are required to certify a rotation")
	}
	identity := entity.PrimaryIdentity()
	if identity == nil || identity.UserId == nil {
		return errors.New("new PGP key has no primary identity")
	}
	signerIdentity := signer.PrimaryIdentity()
	if signerIdentity == nil || signerIdentity.UserId == nil {
		return errors.New("retiring PGP key has no signing identity")
	}
	if err := entity.SignIdentity(identity.UserId.Id, signer, &packet.Config{SigningIdentity: signerIdentity.UserId.Id}); err != nil {
		return fmt.Errorf("certify new PGP key with retiring key: %w", err)
	}
	return nil
}

// RotateSecurityPGPKeypair re-encrypts retained PGP reports and commits their new key fingerprint atomically.
func (s *Server) RotateSecurityPGPKeypair(ctx context.Context) error {
	securityPGPKeypairMu.Lock()
	defer securityPGPKeypairMu.Unlock()
	if s.db == nil {
		return errors.New("security report database is unavailable")
	}
	publicPath, privatePath := s.securityPGPPaths()
	oldPrivateBytes, err := s.ExportSecurityPGPPrivateKey()
	if err != nil {
		return err
	}
	oldRing, err := openpgp.ReadArmoredKeyRing(bytes.NewReader(oldPrivateBytes))
	if err != nil || len(oldRing) != 1 {
		return errors.New("invalid active security PGP private key")
	}
	oldEntity := oldRing[0]
	if oldEntity.PrivateKey.Encrypted {
		return errors.New("active security PGP private key is encrypted")
	}
	identity := ""
	name := strings.TrimSpace(configStringAt(s.config.Values, "server", "branding", "title"))
	if name == "" {
		name = "Timezones API"
	}
	identity = strings.TrimSpace(configStringAt(s.config.Values, "server", "contact", "security", "email"))
	if strings.Contains(identity, "{fqdn}") {
		host := strings.TrimSpace(configStringAt(s.config.Values, "server", "fqdn"))
		if host == "" {
			host = "localhost"
		}
		identity = strings.ReplaceAll(identity, "{fqdn}", host)
	}
	parsed, parseErr := mail.ParseAddress(identity)
	if parseErr != nil {
		return errors.New("a valid security contact is required to rotate the PGP key")
	}
	entity, err := openpgp.NewEntity(name+" Security", "", parsed.Address, &packet.Config{Algorithm: packet.PubKeyAlgoEdDSA, Curve: packet.Curve25519, KeyLifetimeSecs: uint32((2 * 365 * 24 * time.Hour) / time.Second)})
	if err != nil {
		return err
	}
	if err := certifySecurityPGPKey(entity, oldEntity); err != nil {
		return err
	}
	publicBuffer := new(bytes.Buffer)
	pubArmor, err := armor.Encode(publicBuffer, openpgp.PublicKeyType, nil)
	if err != nil {
		return err
	}
	if err = entity.Serialize(pubArmor); err != nil {
		_ = pubArmor.Close()
		return err
	}
	if err = pubArmor.Close(); err != nil {
		return err
	}
	privateBuffer := new(bytes.Buffer)
	privArmor, err := armor.Encode(privateBuffer, openpgp.PrivateKeyType, nil)
	if err != nil {
		return err
	}
	if err = entity.SerializePrivate(privArmor, nil); err != nil {
		_ = privArmor.Close()
		return err
	}
	if err = privArmor.Close(); err != nil {
		return err
	}
	encryptedPrivate, err := s.encryptPGPPrivateKey(privateBuffer.Bytes())
	if err != nil {
		return err
	}
	stagedPublic, stagedPrivate := publicPath+".new", privatePath+".new"
	if err := writeSecurityPGPFile(stagedPublic, publicBuffer.Bytes(), 0644); err != nil {
		return err
	}
	if err := writeSecurityPGPFile(stagedPrivate, encryptedPrivate, 0600); err != nil {
		_ = os.Remove(stagedPublic)
		return err
	}
	committed := false
	defer func() {
		if !committed {
			_ = os.Remove(stagedPublic)
			_ = os.Remove(stagedPrivate)
		}
	}()
	reports, err := s.db.ListSecurityPGPReports(ctx)
	if err != nil {
		return err
	}
	replacements := make(map[string][]byte, len(reports))
	for _, report := range reports {
		message, err := openpgp.ReadMessage(bytes.NewReader(report.Body), openpgp.EntityList{oldEntity}, nil, nil)
		if err != nil {
			return fmt.Errorf("decrypt security report %s: %w", report.TrackingID, err)
		}
		plaintext, err := io.ReadAll(message.UnverifiedBody)
		if err != nil {
			return fmt.Errorf("read security report %s: %w", report.TrackingID, err)
		}
		if message.IsSigned && message.SignatureError != nil {
			return fmt.Errorf("verify security report %s: %w", report.TrackingID, message.SignatureError)
		}
		ciphertext, err := encryptSecurityPGP(entity, entity, plaintext)
		if err != nil {
			return err
		}
		replacements[report.TrackingID] = ciphertext
	}
	fingerprint := strings.ToUpper(fmt.Sprintf("%X", entity.PrimaryKey.Fingerprint))
	created := entity.PrimaryKey.CreationTime.UTC()
	expires := created.Add(2 * 365 * 24 * time.Hour)
	rotated := time.Now().UTC().Format(time.RFC3339)
	metadata := database.SecurityPGPMetadata{Fingerprint: fingerprint, CreatedAt: created.Format(time.RFC3339), ExpiresAt: expires.Format(time.RFC3339), LastRotatedAt: &rotated, KeyserversPublished: "[]"}
	if err := s.db.CommitSecurityPGPRotation(ctx, replacements, metadata); err != nil {
		return err
	}
	committed = true
	oldPath := filepath.Join(filepath.Dir(privatePath), "pgp.priv.old.asc.enc")
	_ = os.Remove(oldPath)
	if err := os.Rename(privatePath, oldPath); err != nil {
		return fmt.Errorf("rotation committed; recover old private key backup: %w", err)
	}
	if err := os.Rename(stagedPrivate, privatePath); err != nil {
		return fmt.Errorf("rotation committed; recover staged private key: %w", err)
	}
	if err := os.Rename(stagedPublic, publicPath); err != nil {
		return fmt.Errorf("rotation committed; recover staged public key: %w", err)
	}
	return nil
}

// RecoverSecurityPGPRotation completes or discards staged key files using the database fingerprint commit marker.
func (s *Server) RecoverSecurityPGPRotation(ctx context.Context) error {
	securityPGPKeypairMu.Lock()
	defer securityPGPKeypairMu.Unlock()
	if s.db == nil {
		return errors.New("security report database is unavailable")
	}
	publicPath, privatePath := s.securityPGPPaths()
	stagedPublic, stagedPrivate := publicPath+".new", privatePath+".new"
	if _, err := os.Stat(stagedPublic); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	staged, err := readSecurityPGPFile(stagedPublic, securityPGPKeyMaxBytes)
	if err != nil {
		return err
	}
	ring, err := openpgp.ReadArmoredKeyRing(bytes.NewReader(staged))
	if err != nil || len(ring) != 1 {
		return errors.New("invalid staged PGP public key")
	}
	fingerprint := strings.ToUpper(fmt.Sprintf("%X", ring[0].PrimaryKey.Fingerprint))
	metadata, err := s.db.GetSecurityPGPMetadata(ctx)
	if err != nil {
		_ = os.Remove(stagedPublic)
		_ = os.Remove(stagedPrivate)
		return err
	}
	if metadata.Fingerprint != fingerprint {
		_ = os.Remove(stagedPublic)
		_ = os.Remove(stagedPrivate)
		return nil
	}
	oldPath := filepath.Join(filepath.Dir(privatePath), "pgp.priv.old.asc.enc")
	if _, err := os.Stat(privatePath); err == nil {
		if _, backupErr := os.Stat(oldPath); errors.Is(backupErr, os.ErrNotExist) {
			if err := os.Rename(privatePath, oldPath); err != nil {
				return err
			}
		}
	}
	if _, err := os.Stat(stagedPrivate); err == nil {
		if err := os.Rename(stagedPrivate, privatePath); err != nil {
			return err
		}
	}
	if err := os.Rename(stagedPublic, publicPath); err != nil {
		return err
	}
	return nil
}
