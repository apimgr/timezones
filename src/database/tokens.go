package database

import (
	"context"
	"crypto/subtle"
	"database/sql"
	"encoding/json"
	"errors"
	"log"
	"time"
)

var (
	ErrTokenNotFound     = errors.New("token not found")
	ErrOwnerNotFound     = errors.New("owner not found")
	ErrTokenLimit        = errors.New("maximum active linked tokens reached")
	ErrTokenNameConflict = errors.New("linked token name already exists")
)

// TokenIssue contains only the persisted representation of a newly generated token.
// Raw token values are accepted only by the caller and are never stored in the database.
type TokenIssue struct {
	ID, OwnerID, Kind              string
	Name                           *string
	Hash, Prefix, Last4, Encrypted string
	CreatedAt                      int64
	ExpiresAt                      *int64
}

// TokenSummary is safe for list and detail responses. It never includes a hash or ciphertext.
type TokenSummary struct {
	ID, Kind                         string
	Name                             *string
	Prefix, Last4                    string
	CreatedAt                        int64
	LastUsedAt, ExpiresAt, RevokedAt *int64
}

// TokenIdentity is the authenticated owner and token kind returned by hash lookup.
type TokenIdentity struct {
	OwnerID, TokenID, Kind, Prefix, Hash string
	ExpiresAt, LastUsedAt                *int64
}
type tokenUsageUpdate struct {
	ownerID string
	at      int64
}

// CreateOwnerPrimary creates an owner and its sole primary token atomically, then records token.created.
func (s *Store) CreateOwnerPrimary(ctx context.Context, issue TokenIssue, source string) error {
	if issue.Kind != "primary" || issue.OwnerID == "" || issue.ID == "" || issue.Hash == "" || issue.Encrypted == "" {
		return errors.New("invalid primary token issue")
	}
	if issue.CreatedAt == 0 {
		issue.CreatedAt = time.Now().Unix()
	}
	return s.Write(ctx, func(tx *sql.Tx) error {
		owners := TableName(s.driver, "owners")
		tokens := TableName(s.driver, "api_tokens")
		if _, err := tx.ExecContext(ctx, "INSERT INTO "+owners+"(id,created_at,last_seen_at) VALUES(?,?,?)", issue.OwnerID, issue.CreatedAt, issue.CreatedAt); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "INSERT INTO "+tokens+"(id,owner_id,kind,name,token_hash,token_prefix,token_last4,token_enc,created_at,expires_at) VALUES(?,?,?,?,?,?,?,?,?,?)", issue.ID, issue.OwnerID, issue.Kind, issue.Name, issue.Hash, issue.Prefix, issue.Last4, issue.Encrypted, issue.CreatedAt, issue.ExpiresAt); err != nil {
			return err
		}
		return s.auditToken(ctx, tx, "token.created", issue.OwnerID, issue.Prefix, source, nil)
	})
}

// CreateLinkedToken adds a named token after enforcing the active-token limit and unique name.
func (s *Store) CreateLinkedToken(ctx context.Context, issue TokenIssue, maxActive int, source string) error {
	if issue.Kind != "linked" || issue.Name == nil || issue.OwnerID == "" || issue.ID == "" || issue.Hash == "" || issue.Encrypted == "" {
		return errors.New("invalid linked token issue")
	}
	if maxActive <= 0 {
		maxActive = 25
	}
	if issue.CreatedAt == 0 {
		issue.CreatedAt = time.Now().Unix()
	}
	return s.Write(ctx, func(tx *sql.Tx) error {
		tokens := TableName(s.driver, "api_tokens")
		var count int
		if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM "+tokens+" WHERE owner_id=? AND kind='linked' AND revoked_at IS NULL AND (expires_at IS NULL OR expires_at>strftime('%s','now'))", issue.OwnerID).Scan(&count); err != nil {
			return err
		}
		if count >= maxActive {
			return ErrTokenLimit
		}
		var exists int
		err := tx.QueryRowContext(ctx, "SELECT 1 FROM "+tokens+" WHERE owner_id=? AND kind='linked' AND name=?", issue.OwnerID, *issue.Name).Scan(&exists)
		if err == nil {
			return ErrTokenNameConflict
		}
		if err != sql.ErrNoRows {
			return err
		}
		if _, err = tx.ExecContext(ctx, "INSERT INTO "+tokens+"(id,owner_id,kind,name,token_hash,token_prefix,token_last4,token_enc,created_at,expires_at) VALUES(?,?,?,?,?,?,?,?,?,?)", issue.ID, issue.OwnerID, issue.Kind, issue.Name, issue.Hash, issue.Prefix, issue.Last4, issue.Encrypted, issue.CreatedAt, issue.ExpiresAt); err != nil {
			return err
		}
		return s.auditToken(ctx, tx, "token.created", issue.OwnerID, issue.Prefix, source, nil)
	})
}

// AuthenticateToken resolves an active, unexpired token hash to its owner and kind.
func (s *Store) AuthenticateToken(ctx context.Context, hash string) (TokenIdentity, error) {
	var out TokenIdentity
	err := s.Read(ctx, func(c context.Context, db *sql.DB) error {
		t := TableName(s.driver, "api_tokens")
		var revoked sql.NullInt64
		var expires, lastUsed sql.NullInt64
		var stored string
		err := db.QueryRowContext(c, "SELECT id,owner_id,kind,token_hash,token_prefix,expires_at,revoked_at,last_used_at FROM "+t+" WHERE token_hash=?", hash).Scan(&out.TokenID, &out.OwnerID, &out.Kind, &stored, &out.Prefix, &expires, &revoked, &lastUsed)
		if err == sql.ErrNoRows {
			return ErrTokenNotFound
		}
		if err != nil {
			return err
		}
		if !VerifyTokenHash(stored, hash) || revoked.Valid || (expires.Valid && expires.Int64 <= time.Now().Unix()) {
			return ErrTokenNotFound
		}
		out.Hash = stored
		out.ExpiresAt = nullableInt(expires)
		out.LastUsedAt = nullableInt(lastUsed)
		return nil
	})
	if err == nil {
		if out.LastUsedAt == nil || time.Since(time.Unix(*out.LastUsedAt, 0)) >= time.Minute {
			s.noteTokenUse(out.TokenID, out.OwnerID, time.Now().Unix())
		}
	}
	return out, err
}

// CheckToken resolves an active token without updating token usage or other state.
func (s *Store) CheckToken(ctx context.Context, hash string) (TokenIdentity, error) {
	var out TokenIdentity
	err := s.Read(ctx, func(c context.Context, db *sql.DB) error {
		t := TableName(s.driver, "api_tokens")
		var revoked, expires, lastUsed sql.NullInt64
		var stored string
		err := db.QueryRowContext(c, "SELECT id,owner_id,kind,token_hash,token_prefix,expires_at,revoked_at,last_used_at FROM "+t+" WHERE token_hash=?", hash).Scan(&out.TokenID, &out.OwnerID, &out.Kind, &stored, &out.Prefix, &expires, &revoked, &lastUsed)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrTokenNotFound
		}
		if err != nil {
			return err
		}
		if !VerifyTokenHash(stored, hash) || revoked.Valid || (expires.Valid && expires.Int64 <= time.Now().Unix()) {
			return ErrTokenNotFound
		}
		out.Hash = stored
		out.ExpiresAt = nullableInt(expires)
		out.LastUsedAt = nullableInt(lastUsed)
		return nil
	})
	return out, err
}

// RestorePrimaryToken authenticates a primary token and records token.restored atomically.
func (s *Store) RestorePrimaryToken(ctx context.Context, hash, source string) (TokenIdentity, error) {
	var out TokenIdentity
	err := s.Write(ctx, func(tx *sql.Tx) error {
		t := TableName(s.driver, "api_tokens")
		var stored string
		var expires, revoked sql.NullInt64
		err := tx.QueryRowContext(ctx, "SELECT id,owner_id,kind,token_hash,token_prefix,expires_at,revoked_at FROM "+t+" WHERE token_hash=?", hash).Scan(&out.TokenID, &out.OwnerID, &out.Kind, &stored, &out.Prefix, &expires, &revoked)
		if err == sql.ErrNoRows {
			return ErrTokenNotFound
		}
		if err != nil {
			return err
		}
		if !VerifyTokenHash(stored, hash) || out.Kind != "primary" || revoked.Valid || (expires.Valid && expires.Int64 <= time.Now().Unix()) {
			return ErrTokenNotFound
		}
		out.Hash = stored
		out.ExpiresAt = nullableInt(expires)
		if _, err = tx.ExecContext(ctx, "UPDATE "+TableName(s.driver, "owners")+" SET last_seen_at=? WHERE id=?", time.Now().Unix(), out.OwnerID); err != nil {
			return err
		}
		return s.auditToken(ctx, tx, "token.restored", out.OwnerID, out.Prefix, source, nil)
	})
	return out, err
}

// ListOwnerTokens returns masked token metadata only; hashes and ciphertext never leave the store.
func (s *Store) ListOwnerTokens(ctx context.Context, ownerID string) ([]TokenSummary, error) {
	result := make([]TokenSummary, 0)
	err := s.Read(ctx, func(c context.Context, db *sql.DB) error {
		q := "SELECT id,kind,name,token_prefix,token_last4,created_at,last_used_at,expires_at,revoked_at FROM " + TableName(s.driver, "api_tokens") + " WHERE owner_id=? ORDER BY CASE kind WHEN 'primary' THEN 0 ELSE 1 END,created_at,id"
		rows, err := db.QueryContext(c, q, ownerID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var x TokenSummary
			var name sql.NullString
			var used, expires, revoked sql.NullInt64
			if err = rows.Scan(&x.ID, &x.Kind, &name, &x.Prefix, &x.Last4, &x.CreatedAt, &used, &expires, &revoked); err != nil {
				return err
			}
			x.Name = nullableString(name)
			x.LastUsedAt = nullableInt(used)
			x.ExpiresAt = nullableInt(expires)
			x.RevokedAt = nullableInt(revoked)
			result = append(result, x)
		}
		return rows.Err()
	})
	return result, err
}

// TokenHash returns the indexed credential hash for an owner-scoped token update.
func (s *Store) TokenHash(ctx context.Context, ownerID, tokenID string) (string, error) {
	var hash string
	err := s.Read(ctx, func(c context.Context, db *sql.DB) error {
		err := db.QueryRowContext(c, "SELECT token_hash FROM "+TableName(s.driver, "api_tokens")+" WHERE owner_id=? AND id=? AND revoked_at IS NULL", ownerID, tokenID).Scan(&hash)
		if err == sql.ErrNoRows {
			return ErrTokenNotFound
		}
		return err
	})
	return hash, err
}

// RevealToken audits and returns the encrypted value for exactly one token owned by ownerID.
func (s *Store) RevealToken(ctx context.Context, ownerID, tokenID, expectedKind, source string) (TokenSummary, string, error) {
	var summary TokenSummary
	var encrypted string
	err := s.Write(ctx, func(tx *sql.Tx) error {
		q := "SELECT id,kind,name,token_prefix,token_last4,created_at,last_used_at,expires_at,revoked_at,token_enc FROM " + TableName(s.driver, "api_tokens") + " WHERE owner_id=? AND id=? AND kind=?"
		var name sql.NullString
		var used, expires, revoked sql.NullInt64
		err := tx.QueryRowContext(ctx, q, ownerID, tokenID, expectedKind).Scan(&summary.ID, &summary.Kind, &name, &summary.Prefix, &summary.Last4, &summary.CreatedAt, &used, &expires, &revoked, &encrypted)
		if err == sql.ErrNoRows {
			return ErrTokenNotFound
		}
		if err != nil {
			return err
		}
		if revoked.Valid || (expires.Valid && expires.Int64 <= time.Now().Unix()) {
			return ErrTokenNotFound
		}
		summary.Name = nullableString(name)
		summary.LastUsedAt = nullableInt(used)
		summary.ExpiresAt = nullableInt(expires)
		summary.RevokedAt = nullableInt(revoked)
		return s.auditToken(ctx, tx, "token.revealed", ownerID, summary.Prefix, source, nil)
	})
	return summary, encrypted, err
}

// RotateToken replaces only a token's secret fields in place and records token.rotated.
func (s *Store) RotateToken(ctx context.Context, ownerID, tokenID string, issue TokenIssue, expectedHash, source string) error {
	return s.Write(ctx, func(tx *sql.Tx) error {
		t := TableName(s.driver, "api_tokens")
		var kind, prefix, stored string
		var revoked sql.NullInt64
		err := tx.QueryRowContext(ctx, "SELECT kind,token_prefix,token_hash,revoked_at FROM "+t+" WHERE owner_id=? AND id=?", ownerID, tokenID).Scan(&kind, &prefix, &stored, &revoked)
		if err == sql.ErrNoRows {
			return ErrTokenNotFound
		}
		if err != nil {
			return err
		}
		if revoked.Valid || expectedHash != "" && !VerifyTokenHash(stored, expectedHash) {
			return ErrTokenNotFound
		}
		if issue.Hash == "" || issue.Encrypted == "" || issue.Prefix == "" || issue.OwnerID != ownerID || issue.Kind != kind {
			return errors.New("invalid token rotation")
		}
		now := issue.CreatedAt
		if now == 0 {
			now = time.Now().Unix()
		}
		if _, err = tx.ExecContext(ctx, "UPDATE "+t+" SET token_hash=?,token_prefix=?,token_last4=?,token_enc=?,rotated_at=? WHERE owner_id=? AND id=?", issue.Hash, issue.Prefix, issue.Last4, issue.Encrypted, now, ownerID, tokenID); err != nil {
			return err
		}
		return s.auditToken(ctx, tx, "token.rotated", ownerID, issue.Prefix, source, nil)
	})
}

// UpdateLinkedToken changes a linked token's name and/or expiry without changing its identity.
func (s *Store) UpdateLinkedToken(ctx context.Context, ownerID, tokenID string, name *string, expiresAt **int64) error {
	return s.Write(ctx, func(tx *sql.Tx) error {
		t := TableName(s.driver, "api_tokens")
		var kind string
		var revoked sql.NullInt64
		if err := tx.QueryRowContext(ctx, "SELECT kind,revoked_at FROM "+t+" WHERE owner_id=? AND id=?", ownerID, tokenID).Scan(&kind, &revoked); err == sql.ErrNoRows {
			return ErrTokenNotFound
		} else if err != nil {
			return err
		}
		if kind != "linked" || revoked.Valid {
			return ErrTokenNotFound
		}
		if name != nil {
			var id string
			err := tx.QueryRowContext(ctx, "SELECT id FROM "+t+" WHERE owner_id=? AND kind='linked' AND name=? AND id<>?", ownerID, *name, tokenID).Scan(&id)
			if err == nil {
				return ErrTokenNameConflict
			}
			if err != sql.ErrNoRows {
				return err
			}
		}
		if name != nil && expiresAt != nil {
			_, err := tx.ExecContext(ctx, "UPDATE "+t+" SET name=?,expires_at=? WHERE id=? AND owner_id=?", *name, *expiresAt, tokenID, ownerID)
			return err
		}
		if name != nil {
			_, err := tx.ExecContext(ctx, "UPDATE "+t+" SET name=? WHERE id=? AND owner_id=?", *name, tokenID, ownerID)
			return err
		}
		if expiresAt != nil {
			_, err := tx.ExecContext(ctx, "UPDATE "+t+" SET expires_at=? WHERE id=? AND owner_id=?", *expiresAt, tokenID, ownerID)
			return err
		}
		return nil
	})
}

// RevokeLinkedToken revokes exactly one linked token and records one token.revoked event.
func (s *Store) RevokeLinkedToken(ctx context.Context, ownerID, tokenID, reason, source string) error {
	return s.Write(ctx, func(tx *sql.Tx) error {
		t := TableName(s.driver, "api_tokens")
		var kind, prefix string
		var revoked sql.NullInt64
		err := tx.QueryRowContext(ctx, "SELECT kind,token_prefix,revoked_at FROM "+t+" WHERE owner_id=? AND id=?", ownerID, tokenID).Scan(&kind, &prefix, &revoked)
		if err == sql.ErrNoRows {
			return ErrTokenNotFound
		}
		if err != nil {
			return err
		}
		if kind != "linked" || revoked.Valid {
			return ErrTokenNotFound
		}
		if _, err = tx.ExecContext(ctx, "UPDATE "+t+" SET revoked_at=?,revoked_reason=? WHERE id=? AND owner_id=?", time.Now().Unix(), reason, tokenID, ownerID); err != nil {
			return err
		}
		return s.auditToken(ctx, tx, "token.revoked", ownerID, prefix, source, nil)
	})
}

// RevokeOwner deletes an owner and its tokens atomically and records one owner-level revocation.
// Callers deleting product resources must delete them in this transaction before invoking this method.
func (s *Store) RevokeOwner(ctx context.Context, ownerID, source string, deleteResources func(*sql.Tx) (int64, error)) (int64, int64, error) {
	var tokenCount, resourceCount int64
	err := s.Write(ctx, func(tx *sql.Tx) error {
		if deleteResources != nil {
			n, err := deleteResources(tx)
			if err != nil {
				return err
			}
			resourceCount = n
		}
		if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM "+TableName(s.driver, "api_tokens")+" WHERE owner_id=?", ownerID).Scan(&tokenCount); err != nil {
			return err
		}
		if tokenCount == 0 {
			return ErrOwnerNotFound
		}
		var prefix string
		if err := tx.QueryRowContext(ctx, "SELECT token_prefix FROM "+TableName(s.driver, "api_tokens")+" WHERE owner_id=? AND kind='primary' LIMIT 1", ownerID).Scan(&prefix); err != nil && err != sql.ErrNoRows {
			return err
		}
		metadata := map[string]any{"scope": "owner", "tokens": tokenCount, "resources": resourceCount, "source": source}
		details, err := json.Marshal(metadata)
		if err != nil {
			return err
		}
		if err = s.auditToken(ctx, tx, "token.revoked", ownerID, prefix, source, details); err != nil {
			return err
		}
		result, err := tx.ExecContext(ctx, "DELETE FROM "+TableName(s.driver, "owners")+" WHERE id=?", ownerID)
		if err != nil {
			return err
		}
		n, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if n == 0 {
			return ErrOwnerNotFound
		}
		return nil
	})
	return tokenCount, resourceCount, err
}

func (s *Store) auditToken(ctx context.Context, tx *sql.Tx, action, ownerID, prefix, source string, extra []byte) error {
	var details map[string]any
	if len(extra) > 0 {
		_ = json.Unmarshal(extra, &details)
	}
	if details == nil {
		details = make(map[string]any)
	}
	details["owner_id"] = ownerID
	if prefix != "" {
		details["token_prefix"] = prefix
	}
	if source != "" {
		details["source"] = source
	}
	payload, err := json.Marshal(details)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, "INSERT INTO "+TableName(s.driver, "audit_log")+"(level,category,action,target_type,target_id,details,success) VALUES('security','security',?,'owner',?,?,1)", action, ownerID, string(payload))
	return err
}
func nullableInt(v sql.NullInt64) *int64 {
	if !v.Valid {
		return nil
	}
	x := v.Int64
	return &x
}
func nullableString(v sql.NullString) *string {
	if !v.Valid {
		return nil
	}
	x := v.String
	return &x
}

// VerifyTokenHash compares supplied hash bytes in constant time after the indexed lookup.
func VerifyTokenHash(stored, supplied string) bool {
	return subtle.ConstantTimeCompare([]byte(stored), []byte(supplied)) == 1
}

// TokenCount returns owner token and active linked-token counts in one bounded query.
func (s *Store) TokenCount(ctx context.Context, ownerID string) (int64, int64, error) {
	var all, linked int64
	err := s.Read(ctx, func(c context.Context, db *sql.DB) error {
		q := "SELECT count(*),coalesce(sum(CASE WHEN kind='linked' AND revoked_at IS NULL THEN 1 ELSE 0 END),0) FROM " + TableName(s.driver, "api_tokens") + " WHERE owner_id=?"
		return db.QueryRowContext(c, q, ownerID).Scan(&all, &linked)
	})
	return all, linked, err
}

func (s *Store) noteTokenUse(tokenID, ownerID string, at int64) {
	s.usageMu.Lock()
	defer s.usageMu.Unlock()
	if s.tokenUsage == nil {
		s.tokenUsage = make(map[string]tokenUsageUpdate)
	}
	if pending, ok := s.tokenUsage[tokenID]; ok && at-pending.at < 60 {
		return
	}
	s.tokenUsage[tokenID] = tokenUsageUpdate{ownerID: ownerID, at: at}
}

// FlushTokenUsage persists token and owner activity in one transaction.
func (s *Store) FlushTokenUsage(ctx context.Context) error {
	s.requestMetricsIOMu.Lock()
	defer s.requestMetricsIOMu.Unlock()
	s.usageMu.Lock()
	batch := s.tokenUsage
	s.tokenUsage = make(map[string]tokenUsageUpdate)
	s.usageMu.Unlock()
	requestTotal, requestBuckets := s.takeRequestMetrics()
	if len(batch) == 0 && requestTotal == 0 && len(requestBuckets) == 0 {
		return nil
	}
	err := s.Write(ctx, func(tx *sql.Tx) error {
		tokens := TableName(s.driver, "api_tokens")
		owners := TableName(s.driver, "owners")
		for id, usage := range batch {
			if _, err := tx.ExecContext(ctx, "UPDATE "+tokens+" SET last_used_at=? WHERE id=? AND owner_id=? AND (last_used_at IS NULL OR last_used_at<?)", usage.at, id, usage.ownerID, usage.at-59); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, "UPDATE "+owners+" SET last_seen_at=CASE WHEN last_seen_at<? THEN ? ELSE last_seen_at END WHERE id=?", usage.at, usage.at, usage.ownerID); err != nil {
				return err
			}
		}
		return s.persistRequestMetrics(ctx, tx, requestTotal, requestBuckets)
	})
	if err != nil {
		s.usageMu.Lock()
		for id, usage := range batch {
			if pending, ok := s.tokenUsage[id]; !ok || pending.at < usage.at {
				s.tokenUsage[id] = usage
			}
		}
		s.usageMu.Unlock()
		s.restoreRequestMetrics(requestTotal, requestBuckets)
	}
	return err
}

func (s *Store) startUsageFlusher() {
	s.usageMu.Lock()
	s.tokenUsage = make(map[string]tokenUsageUpdate)
	s.usageStop = make(chan struct{})
	s.usageDone = make(chan struct{})
	stop, done := s.usageStop, s.usageDone
	s.usageMu.Unlock()
	go func() {
		defer close(done)
		ticker := time.NewTicker(30 * time.Second)
		defer ticker.Stop()
		flush := func() {
			if err := s.FlushTokenUsage(context.Background()); err != nil {
				log.Printf("WARN db.hot_metrics_flush_failed")
				return
			}
			if err := s.RefreshRequestMetrics(context.Background()); err != nil {
				log.Printf("WARN db.request_metrics_refresh_failed")
			}
		}
		for {
			select {
			case <-ticker.C:
				flush()
			case <-stop:
				flush()
				return
			}
		}
	}()
}
