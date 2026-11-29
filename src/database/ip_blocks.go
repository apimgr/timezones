package database

import (
	"context"
	"database/sql"
	"errors"
	"net/netip"
	"time"
)

// IPBlock is a persisted temporary abuse block.
type IPBlock struct {
	IP           string
	Type         string
	Reason       string
	BlockedAt    int64
	ExpiresAt    *int64
	OffenseCount int
	AutoBlocked  bool
}

// BlockIP records or extends a temporary block for one normalized address.
func (store *Store) BlockIP(ctx context.Context, value, reason string, expiresAt time.Time, offenseCount int) (bool, error) {
	if store == nil || !expiresAt.After(time.Now()) {
		return false, errors.New("temporary IP block expiry must be in the future")
	}
	address, err := netip.ParseAddr(value)
	if err != nil {
		return false, errors.New("temporary IP block address is invalid")
	}
	address = address.WithZone("").Unmap()
	if offenseCount < 1 {
		offenseCount = 1
	}
	query := "INSERT INTO " + TableName(store.driver, "ip_blocks") + "(ip,block_type,reason,blocked_at,expires_at,offense_count,auto_blocked) VALUES(?,?,?,?,?,?,1) ON CONFLICT(ip) DO UPDATE SET reason=excluded.reason,expires_at=excluded.expires_at,offense_count=MAX(" + TableName(store.driver, "ip_blocks") + ".offense_count,excluded.offense_count),auto_blocked=1"
	created := false
	err = store.Write(ctx, func(tx *sql.Tx) error {
		var existing int
		check := "SELECT 1 FROM " + TableName(store.driver, "ip_blocks") + " WHERE ip=? AND expires_at>?"
		if queryErr := tx.QueryRowContext(ctx, check, address.String(), time.Now().Unix()).Scan(&existing); queryErr != nil && !errors.Is(queryErr, sql.ErrNoRows) {
			return queryErr
		} else if queryErr == nil {
			created = false
		} else {
			created = true
		}
		_, err := tx.ExecContext(ctx, query, address.String(), "temporary", reason, time.Now().Unix(), expiresAt.Unix(), offenseCount)
		return err
	})
	return created, err
}

// IsIPBlocked reports whether a non-expired automatic block matches the address.
func (store *Store) IsIPBlocked(ctx context.Context, value string) (bool, error) {
	if store == nil {
		return false, errors.New("database is unavailable")
	}
	address, err := netip.ParseAddr(value)
	if err != nil {
		return false, nil
	}
	address = address.WithZone("").Unmap()
	blocked := false
	err = store.Read(ctx, func(ctx context.Context, db *sql.DB) error {
		query := "SELECT 1 FROM " + TableName(store.driver, "ip_blocks") + " WHERE ip=? AND (expires_at IS NULL OR expires_at>?) LIMIT 1"
		var marker int
		queryErr := db.QueryRowContext(ctx, query, address.String(), time.Now().Unix()).Scan(&marker)
		if errors.Is(queryErr, sql.ErrNoRows) {
			return nil
		}
		if queryErr != nil {
			return queryErr
		}
		blocked = true
		return nil
	})
	return blocked, err
}

// CleanupExpiredIPBlocks removes temporary blocks whose expiry has passed.
func (store *Store) CleanupExpiredIPBlocks(ctx context.Context, now time.Time) (int64, error) {
	if store == nil {
		return 0, errors.New("database is unavailable")
	}
	if now.IsZero() {
		now = time.Now()
	}
	var affected int64
	err := store.Write(ctx, func(tx *sql.Tx) error {
		result, err := tx.ExecContext(ctx, "DELETE FROM "+TableName(store.driver, "ip_blocks")+" WHERE expires_at IS NOT NULL AND expires_at<=?", now.Unix())
		if err != nil {
			return err
		}
		affected, err = result.RowsAffected()
		return err
	})
	return affected, err
}
