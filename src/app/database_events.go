package app

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"log"
	"sync"
	"time"

	"github.com/apimgr/timezones/src/config"
	"github.com/apimgr/timezones/src/database"
	"github.com/apimgr/timezones/src/server"
)

type databaseMirrorEvents struct {
	mu                sync.Mutex
	cfg               *config.Config
	store             *database.Store
	degradedSince     time.Time
	lastNotification  time.Time
	repeat            time.Duration
	pending           []func()
}

func newDatabaseMirrorEvents(cfg *config.Config) *databaseMirrorEvents {
	repeat := 24 * time.Hour
	if configured, ok := nestedConfigValue(cfg.Values, "server", "notifications", "database_error", "repeat").(string); ok {
		if parsed, err := time.ParseDuration(configured); err == nil && parsed > 0 {
			repeat = parsed
		}
	}
	return &databaseMirrorEvents{cfg: cfg, repeat: repeat}
}

func (events *databaseMirrorEvents) attach(store *database.Store) {
	events.mu.Lock()
	events.store = store
	pending := events.pending
	events.pending = nil
	events.mu.Unlock()
	for _, event := range pending {
		event()
	}
}

func (events *databaseMirrorEvents) degraded(cause error) {
	events.mu.Lock()
	store := events.store
	if store == nil {
		events.pending = append(events.pending, func() { events.degraded(cause) })
		events.mu.Unlock()
		return
	}
	now := time.Now().UTC()
	first := events.degradedSince.IsZero()
	if first {
		events.degradedSince = now
	}
	notify := first || now.Sub(events.lastNotification) >= events.repeat
	if notify {
		events.lastNotification = now
	}
	since := events.degradedSince
	events.mu.Unlock()
	log.Printf("ERROR: Database degraded: the remote database is unreachable; running from the local SQLite mirror. Fix the remote database now: writes are kept locally and synced when it returns.")
	if first {
		events.writeAudit("database.degraded", "error", map[string]string{"since": since.Format(time.RFC3339)})
	}
	if notify {
		if err := server.SendDatabaseErrorNotice(context.Background(), events.cfg, since.Format(time.RFC3339), "remote database connection failed"); err != nil {
			log.Printf("WARN: database outage notification could not be sent: %v", err)
		}
	}
	_ = cause
}

func (events *databaseMirrorEvents) recovered(conflicts int) {
	events.mu.Lock()
	store := events.store
	since := events.degradedSince
	if store == nil {
		events.pending = append(events.pending, func() { events.recovered(conflicts) })
		events.mu.Unlock()
		return
	}
	events.degradedSince = time.Time{}
	events.lastNotification = time.Time{}
	events.mu.Unlock()
	if store == nil {
		return
	}
	if since.IsZero() {
		since = time.Now().UTC()
	}
	duration := time.Since(since).Round(time.Second)
	log.Printf("INFO: Database connection recovered, mirror synced")
	events.writeAudit("database.recovered", "info", map[string]string{"since": since.Format(time.RFC3339), "duration": duration.String(), "conflicts": fmt.Sprint(conflicts)})
	if err := server.SendDatabaseRecoveredNotice(context.Background(), events.cfg, since.Format(time.RFC3339), duration.String(), conflicts); err != nil {
		log.Printf("WARN: database recovery notification could not be sent: %v", err)
	}
}

func (events *databaseMirrorEvents) conflict(conflict database.MirrorConflict) {
	events.mu.Lock()
	if events.store == nil {
		events.pending = append(events.pending, func() { events.conflict(conflict) })
		events.mu.Unlock()
		return
	}
	events.mu.Unlock()
	if conflict.Table == database.TableName("libsql", "audit_log") {
		return
	}
	events.writeAudit("database.sync_conflict", "warning", map[string]string{
		"table": conflict.Table, "row_key": conflict.RowKey,
		"local_updated_at": conflict.LocalUpdatedAt, "remote_updated_at": conflict.RemoteUpdatedAt,
	})
}

func (events *databaseMirrorEvents) writeAudit(action, level string, details map[string]string) {
	events.mu.Lock()
	store := events.store
	events.mu.Unlock()
	if store == nil {
		return
	}
	encoded, err := json.Marshal(details)
	if err != nil {
		return
	}
	driver, _ := events.cfg.Server.Database["driver"].(string)
	table := database.TableName(driver, "audit_log")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := store.Write(ctx, func(tx *sql.Tx) error {
		_, writeErr := tx.ExecContext(ctx, "INSERT INTO "+table+"(level,category,action,details,success) VALUES(?,?,?,?,?)", level, "system", action, string(encoded), level == "info")
		return writeErr
	}); err != nil {
		log.Printf("WARN: database mirror audit event %s could not be recorded", action)
	}
}
