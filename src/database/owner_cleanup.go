package database

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// PurgeIdleOwners deletes idle owners only when the project resource table proves they own nothing.
func (s *Store) PurgeIdleOwners(ctx context.Context, idleDays int) (int64, error) {
	if idleDays <= 0 {
		return 0, nil
	}
	resources := TableName(s.driver, "resources")
	exists := false
	err := s.Read(ctx, func(readCtx context.Context, db *sql.DB) error {
		return db.QueryRowContext(readCtx, "SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name=?)", resources).Scan(&exists)
	})
	if err != nil {
		return 0, err
	}
	if !exists {
		return 0, nil
	}
	hasOwnerID := false
	err = s.Read(ctx, func(readCtx context.Context, db *sql.DB) error {
		rows, err := db.QueryContext(readCtx, "PRAGMA table_info("+resources+")")
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var cid, notnull, primary int
			var name, kind string
			var defaultValue any
			if err := rows.Scan(&cid, &name, &kind, &notnull, &defaultValue, &primary); err != nil {
				return err
			}
			if name == "owner_id" {
				hasOwnerID = true
			}
		}
		return rows.Err()
	})
	if err != nil {
		return 0, err
	}
	if !hasOwnerID {
		return 0, errors.New("resource table has no owner_id column")
	}
	cutoff := time.Now().UTC().AddDate(0, 0, -idleDays).Unix()
	owners := TableName(s.driver, "owners")
	tokens := TableName(s.driver, "api_tokens")
	audit := TableName(s.driver, "audit_log")
	var purged int64
	for {
		batch := make([]string, 0, 500)
		err = s.Read(ctx, func(readCtx context.Context, db *sql.DB) error {
			rows, err := db.QueryContext(readCtx, "SELECT o.id FROM "+owners+" o WHERE o.last_seen_at<=? AND NOT EXISTS(SELECT 1 FROM "+resources+" r WHERE r.owner_id=o.id) ORDER BY o.last_seen_at,o.id LIMIT 500", cutoff)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var id string
				if err := rows.Scan(&id); err != nil {
					return err
				}
				batch = append(batch, id)
			}
			return rows.Err()
		})
		if err != nil {
			return purged, err
		}
		if len(batch) == 0 {
			return purged, nil
		}
		batchPurged := int64(0)
		err = s.Write(ctx, func(tx *sql.Tx) error {
			batchPurged = 0
			for _, id := range batch {
				var hasResource int
				if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM "+resources+" WHERE owner_id=?)", id).Scan(&hasResource); err != nil {
					return err
				}
				if hasResource != 0 {
					continue
				}
				if _, err := tx.ExecContext(ctx, "DELETE FROM "+tokens+" WHERE owner_id=?", id); err != nil {
					return err
				}
				result, err := tx.ExecContext(ctx, "DELETE FROM "+owners+" WHERE id=? AND last_seen_at<=?", id, cutoff)
				if err != nil {
					return err
				}
				deleted, err := result.RowsAffected()
				if err != nil {
					return err
				}
				if deleted == 0 {
					continue
				}
				details, _ := json.Marshal(map[string]string{"source": "scheduler", "reason": "idle_owner_without_resources"})
				if _, err := tx.ExecContext(ctx, "INSERT INTO "+audit+"(level,category,action,target_type,target_id,details,success) VALUES('info','owner','owner.idle_purged','owner',?,?,1)", id, string(details)); err != nil {
					return err
				}
				batchPurged += deleted
			}
			return nil
		})
		if err != nil {
			return purged, fmt.Errorf("purge idle owners: %w", err)
		}
		purged += batchPurged
		select {
		case <-ctx.Done():
			return purged, ctx.Err()
		case <-time.After(10 * time.Millisecond):
		}
	}
}
