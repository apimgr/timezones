package database

import (
	"context"
	"database/sql"
	"errors"
	"strings"
)

var ErrTokenPrefixAmbiguous = errors.New("token prefix matches multiple tokens")

// OperatorTokenSummary exposes non-secret token metadata for maintenance commands.
type OperatorTokenSummary struct {
	ID, OwnerID, Kind string
	Name              *string
	Prefix            string
	CreatedAt         int64
	LastUsedAt        *int64
	ExpiresAt         *int64
	RevokedAt         *int64
}

// ListOperatorTokens returns every token's non-secret metadata for an authorized operator.
func (s *Store) ListOperatorTokens(ctx context.Context) ([]OperatorTokenSummary, error) {
	result := make([]OperatorTokenSummary, 0)
	err := s.Read(ctx, func(readCtx context.Context, db *sql.DB) error {
		query := "SELECT id,owner_id,kind,name,token_prefix,created_at,last_used_at,expires_at,revoked_at FROM " + TableName(s.driver, "api_tokens") + " ORDER BY token_prefix,id"
		rows, err := db.QueryContext(readCtx, query)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var entry OperatorTokenSummary
			var name sql.NullString
			var used, expires, revoked sql.NullInt64
			if err := rows.Scan(&entry.ID, &entry.OwnerID, &entry.Kind, &name, &entry.Prefix, &entry.CreatedAt, &used, &expires, &revoked); err != nil {
				return err
			}
			entry.Name = nullableString(name)
			entry.LastUsedAt = nullableInt(used)
			entry.ExpiresAt = nullableInt(expires)
			entry.RevokedAt = nullableInt(revoked)
			result = append(result, entry)
		}
		return rows.Err()
	})
	return result, err
}

// FindOperatorTokenByPrefix resolves an operator-entered prefix without returning any secret fields.
func (s *Store) FindOperatorTokenByPrefix(ctx context.Context, prefix string) (OperatorTokenSummary, error) {
	var result OperatorTokenSummary
	prefix = strings.TrimSpace(prefix)
	if len(prefix) < 5 || len(prefix) > 12 || !strings.HasPrefix(prefix, "own_") {
		return result, ErrTokenNotFound
	}
	for _, char := range prefix[4:] {
		if !strings.ContainsRune("0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz", char) {
			return result, ErrTokenNotFound
		}
	}
	entries, err := s.ListOperatorTokens(ctx)
	if err != nil {
		return result, err
	}
	matches := 0
	for _, entry := range entries {
		if strings.HasPrefix(entry.Prefix, prefix) {
			result = entry
			matches++
			if matches > 1 {
				return OperatorTokenSummary{}, ErrTokenPrefixAmbiguous
			}
		}
	}
	if matches == 0 {
		return OperatorTokenSummary{}, ErrTokenNotFound
	}
	return result, nil
}
