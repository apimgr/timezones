package database

import (
	"context"
	"database/sql"
	"time"
)

// RecordHTTPRequest accumulates one eligible request in memory for batched persistence.
func (s *Store) RecordHTTPRequest(at time.Time) {
	hour := at.UTC().Truncate(time.Hour).Unix()
	s.requestMetricsMu.Lock()
	s.requestPending++
	if s.requestBuckets == nil {
		s.requestBuckets = make(map[int64]int64)
	}
	s.requestBuckets[hour]++
	s.requestMetricsMu.Unlock()
}

// FlushRequestMetrics persists accumulated request deltas and retains the rolling 24-hour buckets.
func (s *Store) FlushRequestMetrics(ctx context.Context) error {
	s.requestMetricsIOMu.Lock()
	defer s.requestMetricsIOMu.Unlock()
	total, buckets := s.takeRequestMetrics()
	if total == 0 && len(buckets) == 0 {
		return nil
	}
	err := s.Write(ctx, func(tx *sql.Tx) error { return s.persistRequestMetrics(ctx, tx, total, buckets) })
	if err != nil {
		s.restoreRequestMetrics(total, buckets)
	}
	return err
}

func (s *Store) takeRequestMetrics() (int64, map[int64]int64) {
	s.requestMetricsMu.Lock()
	defer s.requestMetricsMu.Unlock()
	total, buckets := s.requestPending, s.requestBuckets
	s.requestPending = 0
	s.requestBuckets = make(map[int64]int64)
	return total, buckets
}
func (s *Store) restoreRequestMetrics(total int64, buckets map[int64]int64) {
	s.requestMetricsMu.Lock()
	defer s.requestMetricsMu.Unlock()
	s.requestPending += total
	if s.requestBuckets == nil {
		s.requestBuckets = make(map[int64]int64)
	}
	for hour, count := range buckets {
		s.requestBuckets[hour] += count
	}
}
func (s *Store) persistRequestMetrics(ctx context.Context, tx *sql.Tx, total int64, buckets map[int64]int64) error {
	if total > 0 {
		if _, err := tx.ExecContext(ctx, "UPDATE "+TableName(s.driver, "request_metrics")+" SET requests_total=requests_total+? WHERE id=1", total); err != nil {
			return err
		}
	}
	hourly := TableName(s.driver, "request_metrics_hourly")
	for hour, count := range buckets {
		if _, err := tx.ExecContext(ctx, "INSERT INTO "+hourly+"(hour_start,requests_total) VALUES(?,?) ON CONFLICT(hour_start) DO UPDATE SET requests_total=requests_total+excluded.requests_total", hour, count); err != nil {
			return err
		}
	}
	cutoff := time.Now().UTC().Truncate(time.Hour).Add(-23 * time.Hour).Unix()
	_, err := tx.ExecContext(ctx, "DELETE FROM "+hourly+" WHERE hour_start<?", cutoff)
	return err
}

// RefreshRequestMetrics reads persistent aggregates into the cache used by health and metrics.
func (s *Store) RefreshRequestMetrics(ctx context.Context) error {
	s.requestMetricsIOMu.Lock()
	defer s.requestMetricsIOMu.Unlock()
	var total, rolling int64
	cutoff := time.Now().UTC().Truncate(time.Hour).Add(-23 * time.Hour).Unix()
	err := s.Read(ctx, func(readCtx context.Context, db *sql.DB) error {
		if err := db.QueryRowContext(readCtx, "SELECT requests_total FROM "+TableName(s.driver, "request_metrics")+" WHERE id=1").Scan(&total); err != nil {
			return err
		}
		return db.QueryRowContext(readCtx, "SELECT coalesce(sum(requests_total),0) FROM "+TableName(s.driver, "request_metrics_hourly")+" WHERE hour_start>=?", cutoff).Scan(&rolling)
	})
	if err != nil {
		return err
	}
	s.requestStatsMu.Lock()
	s.requestTotal = total
	s.request24h = rolling
	s.requestStatsMu.Unlock()
	return nil
}

// CachedRequestMetrics returns the latest persisted lifetime and 24-hour aggregates without database I/O.
func (s *Store) CachedRequestMetrics() (int64, int64) {
	s.requestStatsMu.RLock()
	total, rolling := s.requestTotal, s.request24h
	s.requestStatsMu.RUnlock()
	s.requestMetricsMu.Lock()
	total += s.requestPending
	cutoff := time.Now().UTC().Truncate(time.Hour).Add(-23 * time.Hour).Unix()
	for hour, count := range s.requestBuckets {
		if hour >= cutoff {
			rolling += count
		}
	}
	s.requestMetricsMu.Unlock()
	return total, rolling
}
