package server

import (
	"bufio"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/apimgr/timezones/src/config"
	"github.com/apimgr/timezones/src/database"
)

const installationSecretGrace = 7 * 24 * time.Hour

// RotateInstallationSecret replaces the root secret while preserving in-flight
// security identifiers and the encrypted PGP private key during the grace period.
func RotateInstallationSecret(ctx context.Context, configDir, logsDir string, cfg *config.Config, store *database.Store, actorIP, reason string) error {
	if cfg == nil || store == nil || strings.TrimSpace(actorIP) == "" || strings.TrimSpace(reason) == "" {
		return errors.New("installation secret rotation requires an operator, reason, and database")
	}
	application := New(nil, cfg, "", "", "", "", "")
	application.SetDatabase(store)
	application.SetConfigDir(configDir)
	if err := RecoverInstallationSecretRotation(ctx, application, logsDir); err != nil {
		return err
	}
	if previous, until, _, _, err := store.InstallationRotationState(ctx); err != nil {
		return err
	} else if previous != "" && until != "" && !expired(until, time.Now().UTC()) {
		return errors.New("previous installation secret is still in its grace period")
	}
	if err := store.DeleteInstallationRotationPrevious(ctx); err != nil {
		return err
	}
	currentText, err := store.GetSecret(ctx, "installation_secret")
	if err != nil {
		return err
	}
	current, err := decodeInstallationSecret(currentText)
	if err != nil {
		return err
	}
	defer clear(current)
	newSecret := make([]byte, 32)
	if _, err := rand.Read(newSecret); err != nil {
		return fmt.Errorf("generate installation secret: %w", err)
	}
	defer clear(newSecret)
	until := time.Now().UTC().Add(installationSecretGrace).Format(time.RFC3339)
	if err := store.RotateInstallationSecret(ctx, currentText, base64.StdEncoding.EncodeToString(newSecret), until, actorIP, reason); err != nil {
		return err
	}
	return RecoverInstallationSecretRotation(ctx, application, logsDir)
}

// RecoverInstallationSecretRotation reseals the PGP private key after an
// interrupted rotation and writes the durable audit event before retiring grace data.
func RecoverInstallationSecretRotation(ctx context.Context, application *Server, logsDir string) error {
	if application == nil || application.db == nil {
		return nil
	}
	previous, until, actorIP, reason, err := application.db.InstallationRotationState(ctx)
	if err != nil || previous == "" {
		return err
	}
	publicPath, privatePath := application.securityPGPPaths()
	if envelope, readErr := readSecurityPGPFile(privatePath, securityPGPKeyMaxBytes); readErr == nil {
		active, activeErr := decryptPGPPrivateKeyWithActiveSecret(application, envelope)
		if activeErr != nil {
			plaintext, decryptErr := application.decryptPGPPrivateKey(envelope)
			if decryptErr != nil {
				return errors.New("recover installation secret rotation: PGP private key is unreadable")
			}
			defer clear(plaintext)
			resealed, sealErr := application.encryptPGPPrivateKey(plaintext)
			if sealErr != nil {
				return errors.New("recover installation secret rotation: could not reseal PGP private key")
			}
			if writeErr := writeSecurityPGPFile(privatePath, resealed, 0600); writeErr != nil {
				return fmt.Errorf("recover installation secret rotation: could not store PGP private key: %w", writeErr)
			}
		} else {
			clear(active)
		}
	} else if !errors.Is(readErr, os.ErrNotExist) {
		return readErr
	} else if _, statErr := os.Lstat(publicPath); statErr == nil {
		return errors.New("recover installation secret rotation: PGP public key exists without its private key")
	}
	if err := recordInstallationSecretRotated(ctx, application.db, logsDir, application.config, until, actorIP, reason); err != nil {
		return err
	}
	if expired(until, time.Now().UTC()) {
		return application.db.DeleteInstallationRotationPrevious(ctx)
	}
	return nil
}

func recordInstallationSecretRotated(ctx context.Context, store *database.Store, logsDir string, cfg *config.Config, until, actorIP, reason string) error {
	encryptionAuditMu.Lock()
	defer encryptionAuditMu.Unlock()
	path := filepath.Join(logsDir, "audit.log")
	if err := os.MkdirAll(logsDir, 0700); err != nil {
		return err
	}
	mode, owner, group, err := configureEncryptionAuditPermissions(logsDir, cfg)
	if err != nil {
		return err
	}
	priorID, alreadyRecorded, previous, chainReason, chainLine, err := scanInstallationAudit(path, until)
	if err != nil {
		return err
	}
	if alreadyRecorded {
		mirrored, err := store.HasSecurityAuditEvent(ctx, "security.installation_secret_rotated", "installation_secret", until, priorID)
		if err != nil || mirrored {
			return err
		}
		return store.RecordSecurityAuditEvent(ctx, "security.installation_secret_rotated", "installation_secret", until, actorIP, map[string]string{"audit_id": priorID, "reason": reason})
	}
	if chainReason != "" {
		id, idErr := newAuditULID(time.Now().UTC())
		if idErr != nil {
			return idErr
		}
		broken := encryptionAuditEvent{ID: id, Time: time.Now().UTC().Format("2006-01-02T15:04:05.000Z"), Event: "security.audit_chain_broken", Category: "security", Severity: "critical", Actor: map[string]string{"type": "system"}, Target: map[string]string{"type": "file", "id": "audit.log"}, Details: map[string]string{"reason": chainReason, "line": fmt.Sprint(chainLine)}, Result: "failure", Previous: previous}
		line, marshalErr := json.Marshal(broken)
		if marshalErr != nil {
			return marshalErr
		}
		if err := appendEncryptionAuditLine(path, mode, owner, group, line, cfg); err != nil {
			return err
		}
		previous = auditLineHash(line)
	}
	id, err := newAuditULID(time.Now().UTC())
	if err != nil {
		return err
	}
	event := encryptionAuditEvent{ID: id, Time: time.Now().UTC().Format("2006-01-02T15:04:05.000Z"), Event: "security.installation_secret_rotated", Category: "security", Severity: "info", Actor: map[string]string{"type": "operator", "ip": actorIP}, Target: map[string]string{"type": "installation_secret", "id": until}, Details: map[string]string{"reason": reason}, Result: "success", Source: "cli", Previous: previous}
	line, err := json.Marshal(event)
	if err != nil {
		return err
	}
	if err := appendEncryptionAuditLine(path, mode, owner, group, line, cfg); err != nil {
		return err
	}
	return store.RecordSecurityAuditEvent(ctx, event.Event, "installation_secret", until, actorIP, map[string]string{"audit_id": id, "reason": reason})
}

func decryptPGPPrivateKeyWithActiveSecret(application *Server, envelope []byte) ([]byte, error) {
	const prefix = "enc:v1:"
	value := strings.TrimSpace(string(envelope))
	if !strings.HasPrefix(value, prefix) {
		return nil, errors.New("unsupported PGP private key envelope")
	}
	sealed, err := base64.RawStdEncoding.DecodeString(strings.TrimPrefix(value, prefix))
	if err != nil {
		return nil, errors.New("invalid PGP private key envelope")
	}
	key, err := application.securityPGPInstallationKey()
	if err != nil {
		return nil, err
	}
	defer clear(key)
	return decryptSecurityValue(key, sealed)
}

func scanInstallationAudit(path, until string) (string, bool, string, string, int, error) {
	if err := validateAuditFilePath(path); err != nil {
		return "", false, "", "", 0, err
	}
	_, _, previous, chainReason, chainLine, _, err := scanEncryptionAudit(filepath.Dir(path), path, "")
	if err != nil {
		return "", false, "", "", 0, err
	}
	file, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return "", false, previous, chainReason, chainLine, nil
	}
	if err != nil {
		return "", false, "", "", 0, err
	}
	defer file.Close()
	lineNo, found := 0, false
	identifier := ""
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 64*1024), 4*1024*1024)
	for scanner.Scan() {
		lineNo++
		line := scanner.Bytes()
		var entry struct {
			ID     string            `json:"id"`
			Event  string            `json:"event"`
			Prev   string            `json:"prev"`
			Target map[string]string `json:"target"`
		}
		_ = json.Unmarshal(line, &entry)
		if entry.Event == "security.installation_secret_rotated" && entry.Target["id"] == until {
			identifier, found = entry.ID, true
		}
	}
	if err := scanner.Err(); err != nil {
		return "", false, "", "", 0, err
	}
	return identifier, found, previous, chainReason, chainLine, nil
}

func auditLineHash(line []byte) string {
	hash := sha256.Sum256(line)
	return hex.EncodeToString(hash[:])
}
