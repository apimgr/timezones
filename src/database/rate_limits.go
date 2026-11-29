package database

import (
	"context"
	"database/sql"
	"errors"
	"math"
	"time"
)

// ConsumeRateLimit records one request and applies the two-window sliding counter.
func (store *Store) ConsumeRateLimit(ctx context.Context, key string, limit int, window time.Duration, now time.Time) (bool, int, error) {
	if store == nil || key == "" || limit < 1 || window <= 0 {
		return false, 0, errors.New("rate-limit key, positive limit, and window are required")
	}
	if now.IsZero() {
		now = time.Now()
	}
	now = now.UTC()
	var allowed bool
	var retry int
	table := TableName(store.driver, "rate_limits")
	err := store.Write(ctx, func(tx *sql.Tx) error {
		var count, previous, start int64
		err := tx.QueryRowContext(ctx, "SELECT count,prev_count,window_start FROM "+table+" WHERE key=?", key).Scan(&count, &previous, &start)
		if errors.Is(err, sql.ErrNoRows) {
			_, err = tx.ExecContext(ctx, "INSERT INTO "+table+"(key,count,prev_count,window_start,updated_at) VALUES(?,1,0,?,?)", key, now.Unix(), now.Unix())
			allowed = true
			return err
		}
		if err != nil {
			return err
		}
		elapsed := now.Sub(time.Unix(start, 0))
		if elapsed < 0 {
			elapsed = 0
		}
		if elapsed >= window {
			if elapsed < 2*window {
				previous = count
			} else {
				previous = 0
			}
			count, start, elapsed = 0, now.Unix(), 0
		}
		count++
		weighted := float64(count) + float64(previous)*(1-float64(elapsed)/float64(window))
		allowed = weighted <= float64(limit)
		remaining := window - elapsed
		retry = int(math.Ceil(remaining.Seconds()))
		if retry < 1 {
			retry = 1
		}
		_, err = tx.ExecContext(ctx, "UPDATE "+table+" SET count=?,prev_count=?,window_start=?,updated_at=? WHERE key=?", count, previous, start, now.Unix(), key)
		return err
	})
	return allowed, retry, err
}

// RateLimitCount returns the current two-window weighted count and time to reset.
func (store *Store) RateLimitCount(ctx context.Context, key string, window time.Duration, now time.Time) (float64, int, error) {
	if store == nil || key == "" || window <= 0 {
		return 0, 0, errors.New("rate-limit key and window are required")
	}
	if now.IsZero() {
		now = time.Now()
	}
	var weighted float64
	var retry int
	err := store.Read(ctx, func(ctx context.Context, db *sql.DB) error {
		var count, previous, start int64
		err := db.QueryRowContext(ctx, "SELECT count,prev_count,window_start FROM "+TableName(store.driver, "rate_limits")+" WHERE key=?", key).Scan(&count, &previous, &start)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		elapsed := now.Sub(time.Unix(start, 0))
		if elapsed < 0 {
			elapsed = 0
		}
		if elapsed >= window {
			if elapsed >= 2*window {
				previous = 0
			}
			count = 0
			elapsed = 0
		}
		weighted = float64(count) + float64(previous)*(1-float64(elapsed)/float64(window))
		retry = int(math.Ceil((window - elapsed).Seconds()))
		if retry < 1 {
			retry = 1
		}
		return nil
	})
	return weighted, retry, err
}
