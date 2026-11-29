package database

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

var ErrSecurityPGPMetadataUnavailable = errors.New("security PGP metadata is unavailable")
var ErrSecurityOperationRateLimited = errors.New("security operation is rate limited")

// SecurityPGPMetadata stores the public lifecycle state of the project key.
type SecurityPGPMetadata struct {
	Fingerprint         string
	CreatedAt           string
	ExpiresAt           string
	LastRotatedAt       *string
	KeyserversPublished string
	Revoked             bool
}

// SecurityPGPReportCiphertext is an encrypted report body selected for a key rotation.
type SecurityPGPReportCiphertext struct {
	TrackingID string
	Body       []byte
}

// GetSecurityPGPMetadata returns the key lifecycle state without exposing private key material.
func (s *Store) GetSecurityPGPMetadata(ctx context.Context) (SecurityPGPMetadata, error) {
	var metadata SecurityPGPMetadata
	var rotated sql.NullString
	err := s.Read(ctx, func(readCtx context.Context, db *sql.DB) error {
		err := db.QueryRowContext(readCtx, "SELECT fingerprint,created_at,expires_at,last_rotated_at,keyservers_published,revoked FROM "+TableName(s.driver, "security_pgp_metadata")+" WHERE id=1").Scan(&metadata.Fingerprint, &metadata.CreatedAt, &metadata.ExpiresAt, &rotated, &metadata.KeyserversPublished, &metadata.Revoked)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrSecurityPGPMetadataUnavailable
		}
		return err
	})
	if rotated.Valid {
		metadata.LastRotatedAt = &rotated.String
	}
	return metadata, err
}

// SetSecurityPGPMetadata atomically records the active key lifecycle state.
func (s *Store) SetSecurityPGPMetadata(ctx context.Context, metadata SecurityPGPMetadata) error {
	if metadata.Fingerprint == "" || len(metadata.Fingerprint) != 40 || metadata.CreatedAt == "" || metadata.ExpiresAt == "" {
		return errors.New("invalid security PGP metadata")
	}
	keyservers := metadata.KeyserversPublished
	if keyservers == "" {
		keyservers = "[]"
	}
	return s.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "INSERT INTO "+TableName(s.driver, "security_pgp_metadata")+"(id,fingerprint,created_at,expires_at,last_rotated_at,keyservers_published,revoked) VALUES(1,?,?,?,?,?,?) ON CONFLICT(id) DO UPDATE SET fingerprint=excluded.fingerprint,created_at=excluded.created_at,expires_at=excluded.expires_at,last_rotated_at=excluded.last_rotated_at,keyservers_published=excluded.keyservers_published,revoked=excluded.revoked", metadata.Fingerprint, metadata.CreatedAt, metadata.ExpiresAt, metadata.LastRotatedAt, keyservers, metadata.Revoked)
		return err
	})
}

// ListSecurityPGPReports returns all report bodies encrypted to the current project key.
func (s *Store) ListSecurityPGPReports(ctx context.Context) ([]SecurityPGPReportCiphertext, error) {
	reports := make([]SecurityPGPReportCiphertext, 0)
	err := s.Read(ctx, func(readCtx context.Context, db *sql.DB) error {
		rows, err := db.QueryContext(readCtx, "SELECT tracking_id,body_enc FROM "+TableName(s.driver, "security_reports")+" WHERE body_alg='pgp' ORDER BY tracking_id")
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var report SecurityPGPReportCiphertext
			if err := rows.Scan(&report.TrackingID, &report.Body); err != nil {
				return err
			}
			reports = append(reports, report)
		}
		return rows.Err()
	})
	return reports, err
}

// CommitSecurityPGPRotation atomically replaces every PGP body and advances the metadata commit marker.
func (s *Store) CommitSecurityPGPRotation(ctx context.Context, replacements map[string][]byte, metadata SecurityPGPMetadata) error {
	if metadata.Fingerprint == "" || len(metadata.Fingerprint) != 40 || metadata.CreatedAt == "" || metadata.ExpiresAt == "" {
		return errors.New("invalid security PGP metadata")
	}
	if metadata.KeyserversPublished == "" {
		metadata.KeyserversPublished = "[]"
	}
	return s.Write(ctx, func(tx *sql.Tx) error {
		reportsTable := TableName(s.driver, "security_reports")
		rows, err := tx.QueryContext(ctx, "SELECT tracking_id FROM "+reportsTable+" WHERE body_alg='pgp'")
		if err != nil {
			return err
		}
		ids := make([]string, 0, len(replacements))
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				_ = rows.Close()
				return err
			}
			ids = append(ids, id)
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return err
		}
		if err := rows.Close(); err != nil {
			return err
		}
		if len(ids) != len(replacements) {
			return errors.New("security report set changed during PGP rotation")
		}
		for _, id := range ids {
			body, ok := replacements[id]
			if !ok || len(body) == 0 {
				return errors.New("PGP rotation is missing an encrypted report body")
			}
			result, err := tx.ExecContext(ctx, "UPDATE "+reportsTable+" SET body_enc=?,updated_at=CURRENT_TIMESTAMP WHERE tracking_id=? AND body_alg='pgp'", body, id)
			if err != nil {
				return err
			}
			updated, err := result.RowsAffected()
			if err != nil {
				return err
			}
			if updated != 1 {
				return errors.New("security report set changed during PGP rotation")
			}
		}
		_, err = tx.ExecContext(ctx, "INSERT INTO "+TableName(s.driver, "security_pgp_metadata")+"(id,fingerprint,created_at,expires_at,last_rotated_at,keyservers_published,revoked) VALUES(1,?,?,?,?,?,FALSE) ON CONFLICT(id) DO UPDATE SET fingerprint=excluded.fingerprint,created_at=excluded.created_at,expires_at=excluded.expires_at,last_rotated_at=excluded.last_rotated_at,keyservers_published=excluded.keyservers_published,revoked=FALSE", metadata.Fingerprint, metadata.CreatedAt, metadata.ExpiresAt, metadata.LastRotatedAt, metadata.KeyserversPublished)
		return err
	})
}

// MarkSecurityPGPRevoked retains the last fingerprint for audit history after key deletion.
func (s *Store) MarkSecurityPGPRevoked(ctx context.Context) error {
	return s.Write(ctx, func(tx *sql.Tx) error {
		result, err := tx.ExecContext(ctx, "UPDATE "+TableName(s.driver, "security_pgp_metadata")+" SET revoked=TRUE WHERE id=1")
		if err != nil {
			return err
		}
		updated, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if updated == 0 {
			return ErrSecurityPGPMetadataUnavailable
		}
		return nil
	})
}

// ReserveSecurityOperation applies a persistent per-operator cooldown to sensitive actions.
func (s *Store) ReserveSecurityOperation(ctx context.Context, operatorID, operation string, now time.Time, cooldown time.Duration) error {
	if operatorID == "" || operation == "" || cooldown <= 0 {
		return errors.New("invalid security operation reservation")
	}
	return s.Write(ctx, func(tx *sql.Tx) error {
		table := TableName(s.driver, "security_operation_limits")
		var last int64
		err := tx.QueryRowContext(ctx, "SELECT last_at FROM "+table+" WHERE operator_id=? AND operation=?", operatorID, operation).Scan(&last)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		current := now.UTC().Unix()
		if err == nil && current-last < int64(cooldown.Seconds()) {
			return ErrSecurityOperationRateLimited
		}
		_, err = tx.ExecContext(ctx, "INSERT INTO "+table+"(operator_id,operation,last_at) VALUES(?,?,?) ON CONFLICT(operator_id,operation) DO UPDATE SET last_at=excluded.last_at", operatorID, operation, current)
		return err
	})
}

// RecordSecurityAuditEvent stores metadata-only operator events in the append-only audit table.
func (s *Store) RecordSecurityAuditEvent(ctx context.Context, action, targetType, targetID, actorIP string, details map[string]string) error {
	if action == "" || targetType == "" {
		return errors.New("invalid security audit event")
	}
	encoded, err := json.Marshal(details)
	if err != nil {
		return fmt.Errorf("encode security audit event: %w", err)
	}
	return s.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "INSERT INTO "+TableName(s.driver, "audit_log")+"(level,category,action,actor_ip,target_type,target_id,details,success) VALUES('security','security',?,?,?,?,?,1)", action, nullableStringValue(actorIP), targetType, nullableStringValue(targetID), string(encoded))
		return err
	})
}

// HasSecurityAuditEvent reports whether the queryable mirror already has an event ID.
func (s *Store) HasSecurityAuditEvent(ctx context.Context, action, targetType, targetID, auditID string) (bool, error) {
	var found bool
	pattern := `%"audit_id":"` + auditID + `"%`
	err := s.Read(ctx, func(readCtx context.Context, db *sql.DB) error {
		var count int
		err := db.QueryRowContext(readCtx, "SELECT COUNT(*) FROM "+TableName(s.driver, "audit_log")+" WHERE action=? AND target_type=? AND target_id=? AND details LIKE ?", action, targetType, targetID, pattern).Scan(&count)
		found = count > 0
		return err
	})
	return found, err
}

func nullableStringValue(value string) any {
	if value == "" {
		return nil
	}
	return value
}
