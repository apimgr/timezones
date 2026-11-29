package server

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/apimgr/timezones/src/config"
	"github.com/apimgr/timezones/src/database"
)

const encryptionRotationBatchSize = 100

// RotateEncryptionKey stages a new key, persists the wrapped previous key,
// promotes the staged secrets file, and eagerly re-encrypts dependent rows.
func RotateEncryptionKey(ctx context.Context, configDir, logsDir string, cfg *config.Config, store *database.Store, actorIP, reason string) error {
	if cfg == nil || store == nil {
		return errors.New("encryption key rotation is unavailable")
	}
	if strings.TrimSpace(actorIP) == "" || strings.TrimSpace(reason) == "" {
		return errors.New("encryption key rotation requires operator IP and reason")
	}
	oldKey, err := encryptionKey(cfg.Values)
	if err != nil {
		return err
	}
	defer clear(oldKey)
	if err := finishEncryptionRotation(ctx, configDir, logsDir, cfg, store); err != nil {
		return err
	}
	for _, kind := range []string{"token_enc", "report_body_enc", "contact_enc"} {
		current, err := encryptionValuesReadable(ctx, store, kind, oldKey)
		if err != nil {
			return err
		}
		if !current {
			return fmt.Errorf("cannot rotate encryption key while %s rows need recovery", kind)
		}
	}
	newKey := make([]byte, 32)
	if _, err := rand.Read(newKey); err != nil {
		return fmt.Errorf("generate encryption key: %w", err)
	}
	defer clear(newKey)
	if err := config.StageEncryptionKey(configDir, oldKey, newKey); err != nil {
		return err
	}
	if err := persistPreviousEncryptionKey(ctx, store, oldKey, newKey, time.Now().UTC(), actorIP, reason); err != nil {
		return err
	}
	if err := config.CommitStagedEncryptionKey(configDir); err != nil {
		return err
	}
	if err := config.SetEncryptionKey(cfg, newKey); err != nil {
		return err
	}
	if err := reencryptDependentRows(ctx, store, newKey, oldKey); err != nil {
		return err
	}
	return recordEncryptionRotationVersion(ctx, store, logsDir, configIntAt(cfg.Values, "server", "security", "encryption_key_version"), cfg, actorIP, reason)
}

// RecoverEncryptionKeyRotation resumes a staged promotion and finishes pending
// ciphertext migration before the server can accept requests.
func RecoverEncryptionKeyRotation(ctx context.Context, configDir, logsDir string, cfg *config.Config, store *database.Store) error {
	if cfg == nil || store == nil {
		return nil
	}
	currentKey, err := encryptionKey(cfg.Values)
	if err != nil {
		return err
	}
	defer clear(currentKey)
	stagedKey, staged, err := config.StagedEncryptionKey(configDir)
	if err != nil {
		return err
	}
	if staged {
		defer clear(stagedKey)
		stored, until, err := store.EncryptionRotationState(ctx)
		if err != nil {
			return fmt.Errorf("read encryption rotation state: %w", err)
		}
		previous := append([]byte(nil), currentKey...)
		defer func() { clear(previous) }()
		if stored != "" {
			if unwrapped, unwrapErr := unwrapEncryptionKey(stagedKey, stored); unwrapErr == nil {
				clear(previous)
				previous = unwrapped
			} else {
				// An older rotation may still be in grace. The new staged rotation
				// replaces it only after checking that all rows use currentKey.
				for _, kind := range []string{"token_enc", "report_body_enc", "contact_enc"} {
					readable, err := encryptionValuesReadable(ctx, store, kind, currentKey)
					if err != nil {
						return fmt.Errorf("check %s during staged key recovery: %w", kind, err)
					}
					if !readable {
						rowID, idErr := firstUnreadableEncryptionValue(ctx, store, kind, currentKey)
						if idErr != nil {
							return idErr
						}
						return fmt.Errorf("staged key recovery cannot safely replace prior key metadata: %s row %s is unreadable", encryptionTable(kind), rowID)
					}
				}
			}
		}
		if stored == "" || len(previous) == 0 || until == "" || stored != "" && !keyWraps(stagedKey, stored) {
			wrapped, err := wrapEncryptionKey(stagedKey, currentKey)
			if err != nil {
				return err
			}
			until = time.Now().UTC().Add(30 * 24 * time.Hour).Format(time.RFC3339)
			if err := store.SetEncryptionRotationPrevious(ctx, wrapped, until, "127.0.0.1", "Interrupted rotation recovered at startup"); err != nil {
				return fmt.Errorf("persist previous encryption key: %w", err)
			}
			previous = append(previous[:0], currentKey...)
		}
		if err := config.CommitStagedEncryptionKey(configDir); err != nil {
			return err
		}
		if err := config.SetEncryptionKey(cfg, stagedKey); err != nil {
			return err
		}
		if err := config.RecoverEncryptionKeySecrets(configDir, cfg, stagedKey, previous); err != nil {
			return err
		}
		if err := reencryptDependentRows(ctx, store, stagedKey, previous); err != nil {
			return err
		}
		return recordEncryptionRotationVersion(ctx, store, logsDir, configIntAt(cfg.Values, "server", "security", "encryption_key_version"), cfg)
	}
	return finishEncryptionRotation(ctx, configDir, logsDir, cfg, store)
}

func finishEncryptionRotation(ctx context.Context, configDir, logsDir string, cfg *config.Config, store *database.Store) error {
	currentKey, err := encryptionKey(cfg.Values)
	if err != nil {
		return err
	}
	defer clear(currentKey)
	wrapped, until, err := store.EncryptionRotationState(ctx)
	if err != nil {
		return err
	}
	if wrapped == "" {
		for _, kind := range []string{"token_enc", "report_body_enc", "contact_enc"} {
			readable, checkErr := encryptionValuesReadable(ctx, store, kind, currentKey)
			if checkErr != nil {
				return checkErr
			}
			if !readable {
				rowID, idErr := firstUnreadableEncryptionValue(ctx, store, kind, currentKey)
				if idErr != nil {
					return idErr
				}
				log.Printf("security.decrypt_failed table=%s row_id=%s", encryptionTable(kind), rowID)
				return fmt.Errorf("security.decrypt_failed: %s row %s is unreadable with the active key", encryptionTable(kind), rowID)
			}
		}
		if err := recoverConfigSecretsWithActiveKey(configDir, cfg, currentKey); err != nil {
			return err
		}
		return nil
	}
	previous, err := unwrapEncryptionKey(currentKey, wrapped)
	if err != nil {
		for _, kind := range []string{"token_enc", "report_body_enc", "contact_enc"} {
			readable, checkErr := encryptionValuesReadable(ctx, store, kind, currentKey)
			if checkErr != nil {
				return checkErr
			}
			if !readable {
				rowID, idErr := firstUnreadableEncryptionValue(ctx, store, kind, currentKey)
				if idErr != nil {
					return idErr
				}
				log.Printf("security.decrypt_failed table=%s row_id=%s", encryptionTable(kind), rowID)
				if deleteErr := store.DeleteEncryptionRotationPrevious(ctx); deleteErr != nil {
					return fmt.Errorf("retire unusable previous encryption key after unreadable row %s: %w", rowID, deleteErr)
				}
				return fmt.Errorf("security.decrypt_failed: %s row %s is unreadable with the active key", encryptionTable(kind), rowID)
			}
		}
		if configErr := recoverConfigSecretsWithActiveKey(configDir, cfg, currentKey); configErr != nil {
			if deleteErr := store.DeleteEncryptionRotationPrevious(ctx); deleteErr != nil {
				return fmt.Errorf("retire unusable previous encryption key after config failure: %w", deleteErr)
			}
			return configErr
		}
		if err := recordEncryptionRotationVersion(ctx, store, logsDir, configIntAt(cfg.Values, "server", "security", "encryption_key_version"), cfg); err != nil {
			return err
		}
		if err := store.DeleteEncryptionRotationPrevious(ctx); err != nil {
			return err
		}
		return nil
	}
	defer clear(previous)
	if until != "" && expired(until, time.Now().UTC()) {
		for _, kind := range []string{"token_enc", "report_body_enc", "contact_enc"} {
			readable, err := encryptionValuesReadable(ctx, store, kind, currentKey)
			if err != nil {
				return err
			}
			if !readable {
				rowID, idErr := firstUnreadableEncryptionValue(ctx, store, kind, currentKey)
				if idErr != nil {
					return idErr
				}
				log.Printf("security.decrypt_failed table=%s row_id=%s", encryptionTable(kind), rowID)
				if deleteErr := store.DeleteEncryptionRotationPrevious(ctx); deleteErr != nil {
					return fmt.Errorf("retire expired previous encryption key after unreadable row %s: %w", rowID, deleteErr)
				}
				return fmt.Errorf("security.decrypt_failed: %s row %s is unreadable with the active key", encryptionTable(kind), rowID)
			}
		}
		if configErr := recoverConfigSecretsWithActiveKey(configDir, cfg, currentKey); configErr != nil {
			if deleteErr := store.DeleteEncryptionRotationPrevious(ctx); deleteErr != nil {
				return fmt.Errorf("retire expired previous encryption key after config failure: %w", deleteErr)
			}
			return configErr
		}
		if err := recordEncryptionRotationVersion(ctx, store, logsDir, configIntAt(cfg.Values, "server", "security", "encryption_key_version"), cfg); err != nil {
			return err
		}
		return store.DeleteEncryptionRotationPrevious(ctx)
	}
	if err := config.RecoverEncryptionKeySecrets(configDir, cfg, currentKey, previous); err != nil {
		return err
	}
	if err := reencryptDependentRows(ctx, store, currentKey, previous); err != nil {
		return err
	}
	return recordEncryptionRotationVersion(ctx, store, logsDir, configIntAt(cfg.Values, "server", "security", "encryption_key_version"), cfg)
}

func recoverConfigSecretsWithActiveKey(configDir string, cfg *config.Config, currentKey []byte) error {
	if err := config.RecoverEncryptionKeySecrets(configDir, cfg, currentKey, currentKey); err != nil {
		keyPath := "unknown"
		if message := strings.TrimPrefix(err.Error(), "recover "); message != err.Error() {
			keyPath, _, _ = strings.Cut(message, ":")
		}
		log.Printf("security.decrypt_failed table=secrets.yml row_id=%s", keyPath)
		return fmt.Errorf("security.decrypt_failed: secrets.yml value %s is unreadable with the active key", keyPath)
	}
	return nil
}

func persistPreviousEncryptionKey(ctx context.Context, store *database.Store, oldKey, newKey []byte, now time.Time, actorIP, reason string) error {
	wrapped, err := wrapEncryptionKey(newKey, oldKey)
	if err != nil {
		return err
	}
	return store.SetEncryptionRotationPrevious(ctx, wrapped, now.Add(30*24*time.Hour).Format(time.RFC3339), actorIP, reason)
}

func wrapEncryptionKey(wrappingKey, key []byte) (string, error) {
	wrapped, err := encryptSecurityValue(wrappingKey, key)
	if err != nil {
		return "", err
	}
	return base64.RawStdEncoding.EncodeToString(wrapped), nil
}

func unwrapEncryptionKey(wrappingKey []byte, encoded string) ([]byte, error) {
	wrapped, err := base64.RawStdEncoding.DecodeString(encoded)
	if err != nil {
		wrapped, err = base64.StdEncoding.DecodeString(encoded)
	}
	if err != nil {
		return nil, errors.New("invalid wrapped previous encryption key")
	}
	defer clear(wrapped)
	key, err := decryptSecurityValue(wrappingKey, wrapped)
	if err != nil || len(key) != 32 {
		clear(key)
		return nil, errors.New("previous encryption key cannot be unwrapped")
	}
	return key, nil
}

func keyWraps(key []byte, wrapped string) bool {
	previous, err := unwrapEncryptionKey(key, wrapped)
	if err != nil {
		return false
	}
	clear(previous)
	return true
}

func expired(value string, now time.Time) bool {
	until, err := time.Parse(time.RFC3339, value)
	return err != nil || !now.Before(until)
}

func encryptionValuesReadable(ctx context.Context, store *database.Store, kind string, key []byte) (bool, error) {
	return store.EncryptionValuesCurrent(ctx, kind, func(value []byte) error {
		switch kind {
		case "token_enc":
			_, err := decryptToken(key, string(value))
			return err
		case "report_body_enc", "contact_enc":
			_, err := decryptSecurityValue(key, value)
			return err
		default:
			return errors.New("unknown encrypted value class")
		}
	})
}

func firstUnreadableEncryptionValue(ctx context.Context, store *database.Store, kind string, key []byte) (string, error) {
	after := ""
	for {
		batch, err := store.ListEncryptionValues(ctx, kind, after, encryptionRotationBatchSize)
		if err != nil {
			return "", err
		}
		if len(batch) == 0 {
			return "unknown", nil
		}
		for _, item := range batch {
			if _, err := decryptCiphertext(kind, key, item.Value); err != nil {
				return item.ID, nil
			}
			after = item.ID
		}
		if len(batch) < encryptionRotationBatchSize {
			return "unknown", nil
		}
	}
}

func reencryptDependentRows(ctx context.Context, store *database.Store, currentKey, previousKey []byte) error {
	for _, kind := range []string{"token_enc", "report_body_enc", "contact_enc"} {
		after := ""
		for {
			batch, err := store.ListEncryptionValues(ctx, kind, after, encryptionRotationBatchSize)
			if err != nil {
				return fmt.Errorf("list %s for encryption rotation: %w", kind, err)
			}
			changed := make([]database.EncryptedValue, 0, len(batch))
			for _, item := range batch {
				if _, err := decryptCiphertext(kind, currentKey, item.Value); err == nil {
					after = item.ID
					continue
				}
				plaintext, err := decryptCiphertext(kind, previousKey, item.Value)
				if err != nil {
					log.Printf("security.decrypt_failed table=%s row_id=%s", encryptionTable(kind), item.ID)
					return fmt.Errorf("encrypted value is unreadable in %s row %s", encryptionTable(kind), item.ID)
				}
				ciphertext, err := encryptCiphertext(kind, currentKey, plaintext)
				clear(plaintext)
				if err != nil {
					return fmt.Errorf("encrypt %s row %s: %w", encryptionTable(kind), item.ID, err)
				}
				item.Value = ciphertext
				changed = append(changed, item)
				after = item.ID
			}
			if len(changed) > 0 {
				if err := store.ReplaceEncryptionValues(ctx, kind, changed); err != nil {
					return fmt.Errorf("replace %s encryption batch: %w", kind, err)
				}
			}
			if len(batch) < encryptionRotationBatchSize {
				break
			}
		}
	}
	return nil
}

func decryptCiphertext(kind string, key, ciphertext []byte) ([]byte, error) {
	switch kind {
	case "token_enc":
		plaintext, err := decryptToken(key, string(ciphertext))
		return []byte(plaintext), err
	case "report_body_enc", "contact_enc":
		return decryptSecurityValue(key, ciphertext)
	default:
		return nil, errors.New("unknown encrypted value class")
	}
}

func encryptCiphertext(kind string, key, plaintext []byte) ([]byte, error) {
	switch kind {
	case "token_enc":
		ciphertext, err := encryptToken(key, string(plaintext))
		return []byte(ciphertext), err
	case "report_body_enc", "contact_enc":
		return encryptSecurityValue(key, plaintext)
	default:
		return nil, errors.New("unknown encrypted value class")
	}
}

func encryptionTable(kind string) string {
	if kind == "token_enc" {
		return "api_tokens"
	}
	return "security_reports"
}

// DecryptStoredToken applies the current key and the grace-period previous key,
// then upgrades a legacy ciphertext in place when fallback succeeds.
func DecryptStoredToken(ctx context.Context, store *database.Store, tokenID, encrypted string, currentKey []byte) (string, error) {
	plaintext, err := decryptToken(currentKey, encrypted)
	if err == nil {
		return plaintext, nil
	}
	previous, err := previousEncryptionKey(ctx, store, currentKey)
	if err != nil {
		log.Printf("security.decrypt_failed table=api_tokens row_id=%s", tokenID)
		return "", err
	}
	defer clear(previous)
	plaintext, err = decryptToken(previous, encrypted)
	if err != nil {
		log.Printf("security.decrypt_failed table=api_tokens row_id=%s", tokenID)
		return "", errors.New("encrypted token is unreadable")
	}
	replacement, err := encryptToken(currentKey, plaintext)
	if err != nil {
		return "", err
	}
	if err := store.ReplaceEncryptionValues(ctx, "token_enc", []database.EncryptedValue{{ID: tokenID, Original: []byte(encrypted), Value: []byte(replacement)}}); err != nil {
		return "", err
	}
	return plaintext, nil
}

func previousEncryptionKey(ctx context.Context, store *database.Store, currentKey []byte) ([]byte, error) {
	wrapped, until, err := store.EncryptionRotationState(ctx)
	if err != nil || wrapped == "" {
		return nil, errors.New("previous encryption key is unavailable")
	}
	if until != "" && expired(until, time.Now().UTC()) {
		if err := store.DeleteEncryptionRotationPrevious(ctx); err != nil {
			return nil, fmt.Errorf("retire expired previous encryption key: %w", err)
		}
		return nil, errors.New("previous encryption key has expired")
	}
	previous, err := unwrapEncryptionKey(currentKey, wrapped)
	if err != nil {
		return nil, err
	}
	return previous, nil
}

func decryptStoredContact(ctx context.Context, store *database.Store, trackingID string, ciphertext, currentKey []byte) ([]byte, error) {
	plaintext, err := decryptSecurityValue(currentKey, ciphertext)
	if err == nil {
		return plaintext, nil
	}
	previous, err := previousEncryptionKey(ctx, store, currentKey)
	if err != nil {
		log.Printf("security.decrypt_failed table=security_reports row_id=%s", trackingID)
		return nil, err
	}
	defer clear(previous)
	plaintext, err = decryptSecurityValue(previous, ciphertext)
	if err != nil {
		log.Printf("security.decrypt_failed table=security_reports row_id=%s", trackingID)
		return nil, errors.New("encrypted security report contact is unreadable")
	}
	replacement, err := encryptSecurityValue(currentKey, plaintext)
	if err != nil {
		clear(plaintext)
		return nil, err
	}
	if err := store.ReplaceEncryptionValues(ctx, "contact_enc", []database.EncryptedValue{{ID: trackingID, Original: ciphertext, Value: replacement}}); err != nil {
		clear(plaintext)
		return nil, err
	}
	return plaintext, nil
}

// ExportSecurityReportCiphertext upgrades an AES report body encrypted by the grace key before returning it.
func ExportSecurityReportCiphertext(ctx context.Context, store *database.Store, trackingID string, currentKey []byte) (database.SecurityReportCiphertext, error) {
	result, err := store.ExportSecurityReport(ctx, trackingID)
	if err != nil || result.Algorithm != "aes-256-gcm" {
		return result, err
	}
	plaintext, err := decryptSecurityValue(currentKey, result.Body)
	if err == nil {
		clear(plaintext)
		return result, nil
	}
	previous, err := previousEncryptionKey(ctx, store, currentKey)
	if err != nil {
		log.Printf("security.decrypt_failed table=security_reports row_id=%s", trackingID)
		return database.SecurityReportCiphertext{}, err
	}
	defer clear(previous)
	plaintext, err = decryptSecurityValue(previous, result.Body)
	if err != nil {
		log.Printf("security.decrypt_failed table=security_reports row_id=%s", trackingID)
		return database.SecurityReportCiphertext{}, errors.New("encrypted security report body is unreadable")
	}
	defer clear(plaintext)
	replacement, err := encryptSecurityValue(currentKey, plaintext)
	if err != nil {
		return database.SecurityReportCiphertext{}, err
	}
	if err := store.ReplaceEncryptionValues(ctx, "report_body_enc", []database.EncryptedValue{{ID: trackingID, Original: result.Body, Value: replacement}}); err != nil {
		return database.SecurityReportCiphertext{}, err
	}
	result.Body = replacement
	return result, nil
}
