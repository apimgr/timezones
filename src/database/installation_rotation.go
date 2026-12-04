package database

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// InstallationRotationState returns the previous installation secret and its grace expiry.
func (s *Store) InstallationRotationState(ctx context.Context) (previous, until, actorIP, reason string, err error) {
	mirror := s.MirrorEngine()
	servedLocal := false
	err = s.Read(ctx, func(readCtx context.Context, db *sql.DB) error {
		servedLocal = mirror != nil && db == mirror.LocalDB()
		table := TableName(s.driver, "app_secrets")
		values := map[string]*string{
			"installation_secret_previous":          &previous,
			"installation_secret_previous_until":    &until,
			"installation_secret_rotation_actor_ip": &actorIP,
			"installation_secret_rotation_reason":   &reason,
		}
		for name, value := range values {
			if scanErr := db.QueryRowContext(readCtx, "SELECT value FROM "+table+" WHERE name=?", name).Scan(value); scanErr != nil && !errors.Is(scanErr, sql.ErrNoRows) {
				return scanErr
			}
		}
		return nil
	})
	if err == nil && servedLocal {
		for _, value := range []*string{&previous, &until, &actorIP, &reason} {
			if *value == "" {
				continue
			}
			*value, err = mirror.DecryptSecretValue(*value)
			if err != nil {
				return
			}
		}
	}
	return
}

// RotateInstallationSecret atomically moves the active value to its grace-period slot.
func (s *Store) RotateInstallationSecret(ctx context.Context, current, replacement, until, actorIP, reason string) error {
	if current == "" || replacement == "" || until == "" || reason == "" {
		return errors.New("invalid installation secret rotation")
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	return s.Write(ctx, func(tx *sql.Tx) error {
		table := TableName(s.driver, "app_secrets")
		var actual string
		if err := tx.QueryRowContext(ctx, "SELECT value FROM "+table+" WHERE name='installation_secret'").Scan(&actual); err != nil {
			return err
		}
		decrypted, decryptErr := s.decryptSecretForWrite(actual)
		if decryptErr != nil {
			return decryptErr
		}
		actual = decrypted
		if actual != current {
			return errors.New("installation secret changed during rotation")
		}
		for _, entry := range []Secret{
			{Name: "installation_secret_previous", Value: current},
			{Name: "installation_secret_previous_until", Value: until},
			{Name: "installation_secret_rotation_actor_ip", Value: actorIP},
			{Name: "installation_secret_rotation_reason", Value: reason},
			{Name: "installation_secret", Value: replacement},
		} {
			if _, err := tx.ExecContext(ctx, "INSERT INTO "+table+"(name,value,updated_at) VALUES(?,?,?) ON CONFLICT(name) DO UPDATE SET value=excluded.value,updated_at=excluded.updated_at", entry.Name, entry.Value, now); err != nil {
				return err
			}
		}
		return nil
	})
}

// DeleteInstallationRotationPrevious retires the previous secret and its audit metadata.
func (s *Store) DeleteInstallationRotationPrevious(ctx context.Context) error {
	return s.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "DELETE FROM "+TableName(s.driver, "app_secrets")+" WHERE name IN ('installation_secret_previous','installation_secret_previous_until','installation_secret_rotation_actor_ip','installation_secret_rotation_reason')")
		return err
	})
}
