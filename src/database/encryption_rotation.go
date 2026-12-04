package database

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// EncryptedValue is one ciphertext selected for encryption-key rotation.
type EncryptedValue struct {
	ID       string
	Original []byte
	Value    []byte
}

// EncryptionRotationState returns the wrapped previous key and its expiry.
func (s *Store) EncryptionRotationState(ctx context.Context) (wrapped, until string, err error) {
	mirror := s.MirrorEngine()
	servedLocal := false
	err = s.Read(ctx, func(readCtx context.Context, db *sql.DB) error {
		servedLocal = mirror != nil && db == mirror.LocalDB()
		table := TableName(s.driver, "app_secrets")
		if err := db.QueryRowContext(readCtx, "SELECT value FROM "+table+" WHERE name='encryption_key_previous'").Scan(&wrapped); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return nil
			}
			return err
		}
		return db.QueryRowContext(readCtx, "SELECT value FROM "+table+" WHERE name='encryption_key_previous_until'").Scan(&until)
	})
	if err == nil && servedLocal && wrapped != "" {
		wrapped, err = mirror.DecryptSecretValue(wrapped)
		if err == nil && until != "" {
			until, err = mirror.DecryptSecretValue(until)
		}
	}
	return
}

// EncryptionRotationAuditDetails returns the operator metadata persisted with a pending rotation.
func (s *Store) EncryptionRotationAuditDetails(ctx context.Context) (actorIP, reason string, err error) {
	mirror := s.MirrorEngine()
	servedLocal := false
	err = s.Read(ctx, func(readCtx context.Context, db *sql.DB) error {
		servedLocal = mirror != nil && db == mirror.LocalDB()
		table := TableName(s.driver, "app_secrets")
		if err := db.QueryRowContext(readCtx, "SELECT COALESCE((SELECT value FROM "+table+" WHERE name='encryption_key_rotation_actor_ip'),'')").Scan(&actorIP); err != nil {
			return err
		}
		return db.QueryRowContext(readCtx, "SELECT COALESCE((SELECT value FROM "+table+" WHERE name='encryption_key_rotation_reason'),'')").Scan(&reason)
	})
	if err == nil && servedLocal {
		if actorIP != "" {
			actorIP, err = mirror.DecryptSecretValue(actorIP)
		}
		if err == nil && reason != "" {
			reason, err = mirror.DecryptSecretValue(reason)
		}
	}
	return
}

// SetEncryptionRotationPrevious atomically stores the wrapped old key and grace expiry.
func (s *Store) SetEncryptionRotationPrevious(ctx context.Context, wrapped, until, actorIP, reason string) error {
	if wrapped == "" || until == "" || reason == "" {
		return errors.New("invalid encryption rotation state")
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	return s.Write(ctx, func(tx *sql.Tx) error {
		table := TableName(s.driver, "app_secrets")
		for _, entry := range []Secret{
			{Name: "encryption_key_previous", Value: wrapped},
			{Name: "encryption_key_previous_until", Value: until},
			{Name: "encryption_key_rotation_actor_ip", Value: actorIP},
			{Name: "encryption_key_rotation_reason", Value: reason},
		} {
			if _, err := tx.ExecContext(ctx, "INSERT INTO "+table+"(name,value,updated_at) VALUES(?,?,?) ON CONFLICT(name) DO UPDATE SET value=excluded.value,updated_at=excluded.updated_at", entry.Name, entry.Value, now); err != nil {
				return err
			}
		}
		return nil
	})
}

// DeleteEncryptionRotationPrevious removes stale or unusable previous-key metadata.
func (s *Store) DeleteEncryptionRotationPrevious(ctx context.Context) error {
	return s.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "DELETE FROM "+TableName(s.driver, "app_secrets")+" WHERE name IN ('encryption_key_previous','encryption_key_previous_until','encryption_key_rotation_actor_ip','encryption_key_rotation_reason')")
		return err
	})
}

// ListEncryptionValues returns one bounded, stable batch of ciphertexts.
func (s *Store) ListEncryptionValues(ctx context.Context, kind, after string, limit int) ([]EncryptedValue, error) {
	if limit < 1 || limit > 500 {
		return nil, errors.New("invalid encryption rotation batch size")
	}
	var query string
	switch kind {
	case "token_enc":
		query = "SELECT id,token_enc FROM " + TableName(s.driver, "api_tokens") + " WHERE id>? ORDER BY id LIMIT ?"
	case "report_body_enc":
		query = "SELECT tracking_id,body_enc FROM " + TableName(s.driver, "security_reports") + " WHERE body_alg='aes-256-gcm' AND tracking_id>? ORDER BY tracking_id LIMIT ?"
	case "contact_enc":
		query = "SELECT tracking_id,contact_enc FROM " + TableName(s.driver, "security_reports") + " WHERE contact_enc IS NOT NULL AND length(contact_enc)>0 AND tracking_id>? ORDER BY tracking_id LIMIT ?"
	default:
		return nil, errors.New("unknown encryption rotation value class")
	}
	values := make([]EncryptedValue, 0, limit)
	err := s.ReadWithTimeout(ctx, ComplexReadTimeout, func(readCtx context.Context, db *sql.DB) error {
		rows, err := db.QueryContext(readCtx, query, after, limit)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var value EncryptedValue
			if err := rows.Scan(&value.ID, &value.Value); err != nil {
				return err
			}
			value.Original = append([]byte(nil), value.Value...)
			values = append(values, value)
		}
		return rows.Err()
	})
	return values, err
}

// ReplaceEncryptionValues atomically updates one bounded ciphertext batch.
func (s *Store) ReplaceEncryptionValues(ctx context.Context, kind string, values []EncryptedValue) error {
	if len(values) > 500 {
		return errors.New("encryption rotation batch is too large")
	}
	var query string
	switch kind {
	case "token_enc":
		query = "UPDATE " + TableName(s.driver, "api_tokens") + " SET token_enc=? WHERE id=? AND token_enc=?"
	case "report_body_enc":
		query = "UPDATE " + TableName(s.driver, "security_reports") + " SET body_enc=? WHERE tracking_id=? AND body_enc=? AND body_alg='aes-256-gcm'"
	case "contact_enc":
		query = "UPDATE " + TableName(s.driver, "security_reports") + " SET contact_enc=? WHERE tracking_id=? AND contact_enc=?"
	default:
		return errors.New("unknown encryption rotation value class")
	}
	return s.Write(ctx, func(tx *sql.Tx) error {
		for _, value := range values {
			if value.ID == "" || len(value.Original) == 0 || len(value.Value) == 0 {
				return errors.New("invalid encryption rotation value")
			}
			var result sql.Result
			var err error
			if kind == "token_enc" {
				result, err = tx.ExecContext(ctx, query, string(value.Value), value.ID, string(value.Original))
			} else {
				result, err = tx.ExecContext(ctx, query, value.Value, value.ID, value.Original)
			}
			if err != nil {
				return err
			}
			updated, err := result.RowsAffected()
			if err != nil {
				return err
			}
			if updated != 1 {
				return fmt.Errorf("encrypted value %s disappeared during rotation", value.ID)
			}
		}
		return nil
	})
}

// EncryptionValuesCurrent reports whether every persisted ciphertext can be read with the current key.
func (s *Store) EncryptionValuesCurrent(ctx context.Context, kind string, decrypt func([]byte) error) (bool, error) {
	after := ""
	for {
		batch, err := s.ListEncryptionValues(ctx, kind, after, 100)
		if err != nil {
			return false, err
		}
		if len(batch) == 0 {
			return true, nil
		}
		for _, value := range batch {
			if err := decrypt(value.Value); err != nil {
				return false, nil
			}
			after = value.ID
		}
		if len(batch) < 100 {
			return true, nil
		}
	}
}
