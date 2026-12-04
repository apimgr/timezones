package database

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"time"
)

// RotateAutomaticSecret rotates one scheduled application secret when its
// persisted age reaches the configured interval or force is requested.
func (s *Store) RotateAutomaticSecret(ctx context.Context, name string, interval, grace time.Duration, force bool, now time.Time) (bool, error) {
	if name != "cookie_signing_key" && name != "csrf_token_secret" {
		return false, errors.New("unsupported automatic application secret")
	}
	if interval <= 0 || grace < 0 {
		return false, errors.New("invalid automatic secret rotation interval")
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	newValue := make([]byte, 32)
	if _, err := rand.Read(newValue); err != nil {
		return false, fmt.Errorf("generate automatic secret: %w", err)
	}
	defer clear(newValue)
	encoded := base64.StdEncoding.EncodeToString(newValue)
	stamp := now.UTC().Format(time.RFC3339Nano)
	rotated := false
	err := s.Write(ctx, func(tx *sql.Tx) error {
		table := TableName(s.driver, "app_secrets")
		var current, updated string
		if err := tx.QueryRowContext(ctx, "SELECT value,updated_at FROM "+table+" WHERE name=?", name).Scan(&current, &updated); err != nil {
			return err
		}
		decryptedCurrent, decryptErr := s.decryptSecretForWrite(current)
		if decryptErr != nil {
			return decryptErr
		}
		current = decryptedCurrent
		updatedAt, parseErr := parseSecretUpdatedAt(updated)
		if parseErr != nil {
			return fmt.Errorf("parse %s updated_at: %w", name, parseErr)
		}
		if !force && now.Sub(updatedAt) < interval {
			return nil
		}
		if name == "cookie_signing_key" && grace > 0 {
			until := now.UTC().Add(grace).Format(time.RFC3339)
			for _, entry := range []Secret{
				{Name: name + "_previous", Value: current, UpdatedAt: stamp},
				{Name: name + "_previous_until", Value: until, UpdatedAt: stamp},
			} {
				if _, err := tx.ExecContext(ctx, "INSERT INTO "+table+"(name,value,updated_at) VALUES(?,?,?) ON CONFLICT(name) DO UPDATE SET value=excluded.value,updated_at=excluded.updated_at", entry.Name, entry.Value, entry.UpdatedAt); err != nil {
					return err
				}
			}
		}
		if _, err := tx.ExecContext(ctx, "UPDATE "+table+" SET value=?,updated_at=? WHERE name=?", encoded, stamp, name); err != nil {
			return err
		}
		rotated = true
		return nil
	})
	return rotated, err
}

// CleanupAutomaticSecretGrace removes an expired previous cookie-signing key.
func (s *Store) CleanupAutomaticSecretGrace(ctx context.Context, now time.Time) error {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	return s.Write(ctx, func(tx *sql.Tx) error {
		table := TableName(s.driver, "app_secrets")
		var until string
		err := tx.QueryRowContext(ctx, "SELECT value FROM "+table+" WHERE name='cookie_signing_key_previous_until'").Scan(&until)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		until, err = s.decryptSecretForWrite(until)
		if err != nil {
			return err
		}
		expires, err := time.Parse(time.RFC3339, until)
		if err != nil || !now.Before(expires) {
			_, err = tx.ExecContext(ctx, "DELETE FROM "+table+" WHERE name IN ('cookie_signing_key_previous','cookie_signing_key_previous_until')")
		}
		return err
	})
}

func parseSecretUpdatedAt(value string) (time.Time, error) {
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339, "2006-01-02 15:04:05"} {
		if parsed, err := time.Parse(layout, value); err == nil {
			return parsed.UTC(), nil
		}
	}
	return time.Time{}, errors.New("timestamp is not RFC3339 or SQLite UTC format")
}
