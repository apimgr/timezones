package scheduler

import (
	"bytes"
	"context"
	"errors"
	"log"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/apimgr/timezones/src/database"
)

func openSchedulerTestStore(t *testing.T) *database.Store {
	t.Helper()
	store, err := database.Open(context.Background(), database.Options{Driver: "sqlite", Path: filepath.Join(t.TempDir(), "scheduler.db")})
	if err != nil {
		t.Fatalf("open scheduler database: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store
}

func TestSchedulerRunningLifecycle(t *testing.T) {
	scheduler, err := NewScheduler(context.Background(), openSchedulerTestStore(t), "UTC", nil, time.Hour, log.New(&bytes.Buffer{}, "", 0))
	if err != nil {
		t.Fatalf("NewScheduler() error = %v", err)
	}
	if scheduler.IsRunning() {
		t.Fatal("new scheduler reports running before Start")
	}
	scheduler.Start()
	if !scheduler.IsRunning() {
		t.Fatal("started scheduler does not report running")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := scheduler.Shutdown(ctx); err != nil {
		t.Fatalf("Shutdown() error = %v", err)
	}
	if scheduler.IsRunning() {
		t.Fatal("shut down scheduler reports running")
	}
}

func TestParseScheduleAndNextRun(t *testing.T) {
	location, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name     string
		schedule string
		after    time.Time
		want     time.Time
	}{
		{
			name: "lists steps names and ranges", schedule: "*/15 9-10 * JAN,MAR MON-FRI",
			after: time.Date(2026, time.January, 5, 8, 7, 0, 0, location),
			want:  time.Date(2026, time.January, 5, 9, 0, 0, 0, location),
		},
		{
			name: "day of month and weekday use standard OR semantics", schedule: "0 0 1 * MON",
			after: time.Date(2026, time.January, 31, 12, 0, 0, 0, location),
			want:  time.Date(2026, time.February, 1, 0, 0, 0, 0, location),
		},
		{
			name: "hourly macro", schedule: "@hourly",
			after: time.Date(2026, time.January, 5, 8, 7, 0, 0, location),
			want:  time.Date(2026, time.January, 5, 9, 0, 0, 0, location),
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			spec, err := parseSchedule(test.schedule)
			if err != nil {
				t.Fatalf("parseSchedule(%q): %v", test.schedule, err)
			}
			if got := nextScheduled(spec, test.after, location); !got.Equal(test.want.UTC()) {
				t.Fatalf("nextScheduled() = %s, want %s", got, test.want.UTC())
			}
		})
	}
	interval, err := parseSchedule("@every 10s")
	if err != nil {
		t.Fatal(err)
	}
	instant := time.Date(2026, time.January, 5, 8, 7, 0, 0, time.UTC)
	if got := nextScheduled(interval, instant, time.UTC); !got.Equal(instant.Add(10 * time.Second)) {
		t.Fatalf("interval next run = %s", got)
	}
	for _, invalid := range []string{"", "* * * *", "61 * * * *", "0 25 * * *", "0 0 1 13 *", "0 0 * * 8", "@every 5s", "@every forever"} {
		if _, err := parseSchedule(invalid); err == nil {
			t.Errorf("parseSchedule(%q) unexpectedly succeeded", invalid)
		}
	}
}

func TestBuiltinSchedulerTasksConfiguration(t *testing.T) {
	ids := []string{
		"ssl_renewal", "geoip_update", "blocklist_update", "security_cleanup", "keyserver_retry", "cve_update",
		"update_check", "token_cleanup", "log_rotation", "backup_daily", "backup_hourly", "disk_check",
		"database_check", "healthcheck_self", "tor_health", "i2p_health", "metrics_refresh",
	}
	handlers := make(map[string]func(context.Context) error, len(ids))
	for _, id := range ids {
		handlers[id] = func(context.Context) error { return nil }
	}
	config := map[string]any{"tasks": map[string]any{
		"ssl_renewal":    map[string]any{"enabled": false},
		"database_check": map[string]any{"enabled": false, "schedule": "@every 2m", "retry_on_fail": true, "retry_delay": "1m", "timeout": "45m"},
		"backup_hourly":  map[string]any{"enabled": true},
		"i2p_health":     map[string]any{"enabled": false},
	}}
	tasks := BuiltinSchedulerTasks(config, handlers)
	if len(tasks) != len(ids) {
		t.Fatalf("registered task count = %d, want %d", len(tasks), len(ids))
	}
	byID := make(map[string]ScheduledTask, len(tasks))
	for _, task := range tasks {
		byID[task.ID] = task
	}
	for _, id := range []string{"ssl_renewal", "security_cleanup", "keyserver_retry", "token_cleanup", "log_rotation", "healthcheck_self", "tor_health", "i2p_health"} {
		if !byID[id].Enabled {
			t.Errorf("critical task %q was disabled by configuration", id)
		}
	}
	if byID["backup_hourly"].Enabled != true {
		t.Fatal("explicitly enabled hourly backup stayed disabled")
	}
	if byID["database_check"].Enabled || byID["database_check"].Schedule != "@every 2m" || !byID["database_check"].RetryOnFail || byID["database_check"].RetryDelay != time.Minute || byID["database_check"].Timeout != 45*time.Minute {
		t.Fatalf("database_check override = %+v", byID["database_check"])
	}
	if byID["backup_hourly"].Schedule != "@hourly" {
		t.Fatalf("default hourly schedule = %q", byID["backup_hourly"].Schedule)
	}
	partial := BuiltinSchedulerTasks(nil, map[string]func(context.Context) error{
		"database_check": handlers["database_check"],
	})
	if len(partial) != 1 || partial[0].ID != "database_check" {
		t.Fatalf("tasks with unavailable handlers = %+v", partial)
	}
}

func TestSchedulerPersistsAndRunsMissedTasks(t *testing.T) {
	store := openSchedulerTestStore(t)
	ctx := context.Background()
	completed := make(chan struct{}, 1)
	task := ScheduledTask{ID: "catchup", Name: "catch-up test", Schedule: "@every 1h", Enabled: true, Run: func(context.Context) error { completed <- struct{}{}; return nil }}
	if err := store.UpsertSchedulerTask(ctx, database.SchedulerTask{ID: task.ID, Name: task.Name, Enabled: true, Schedule: task.Schedule}); err != nil {
		t.Fatal(err)
	}
	missed := time.Now().Add(-5 * time.Minute).UTC()
	if err := store.SetSchedulerNextRun(ctx, task.ID, missed); err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	scheduler, err := NewScheduler(ctx, store, "America/New_York", []ScheduledTask{task}, time.Hour, log.New(&logs, "", 0))
	if err != nil {
		t.Fatalf("NewScheduler(): %v", err)
	}
	scheduler.Start()
	select {
	case <-completed:
	case <-time.After(3 * time.Second):
		t.Fatal("missed task did not run during startup recovery")
	}
	shutdownCtx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := scheduler.Shutdown(shutdownCtx); err != nil {
		t.Fatalf("Shutdown(): %v", err)
	}
	history, err := store.SchedulerHistory(ctx, task.ID, 10)
	if err != nil || len(history) != 1 || history[0].Status != "success" {
		t.Fatalf("catch-up history = %+v, %v", history, err)
	}
	if !strings.Contains(logs.String(), "INFO scheduler started tasks=[catchup]") {
		t.Fatalf("scheduler startup log = %q", logs.String())
	}
}

func TestSchedulerPanicRecoveryAndRetryPersistence(t *testing.T) {
	store := openSchedulerTestStore(t)
	var calls atomic.Int32
	task := ScheduledTask{
		ID: "retry", Name: "retry test", Schedule: "@every 1h", Enabled: true, RetryOnFail: true, RetryDelay: time.Millisecond,
		Run: func(context.Context) error {
			if calls.Add(1) < 4 {
				return errors.New("temporary failure")
			}
			return nil
		},
	}
	panicTask := ScheduledTask{ID: "panic", Name: "panic test", Schedule: "@every 1h", Enabled: true, Run: func(context.Context) error { panic("task failure") }}
	var logs bytes.Buffer
	scheduler, err := NewScheduler(context.Background(), store, "UTC", []ScheduledTask{task, panicTask}, time.Hour, log.New(&logs, "", 0))
	if err != nil {
		t.Fatalf("NewScheduler(): %v", err)
	}
	if err := scheduler.invoke(scheduler.taskCtx, task); err != nil {
		t.Fatalf("retry invocation: %v", err)
	}
	if calls.Load() != 4 {
		t.Fatalf("task attempts = %d, want initial attempt plus three retries", calls.Load())
	}
	history, err := store.SchedulerHistory(context.Background(), task.ID, 10)
	if err != nil || len(history) != 1 || history[0].Status != "success" {
		t.Fatalf("retry history = %+v, %v", history, err)
	}
	if err := scheduler.invoke(scheduler.taskCtx, panicTask); err == nil || err.Error() != "task panic: task failure" {
		t.Fatalf("panic invocation error = %v", err)
	}
	history, err = store.SchedulerHistory(context.Background(), panicTask.ID, 10)
	if err != nil || len(history) != 1 || history[0].Status != "failed" || history[0].Error == nil || *history[0].Error != "task panic: task failure" {
		t.Fatalf("panic history = %+v, %v", history, err)
	}
	if err := scheduler.Shutdown(context.Background()); err != nil {
		t.Fatalf("Shutdown(): %v", err)
	}
}

func TestSchedulerShutdownMarksCanceledRunInterrupted(t *testing.T) {
	store := openSchedulerTestStore(t)
	started := make(chan struct{})
	task := ScheduledTask{ID: "shutdown", Name: "shutdown test", Schedule: "@every 1h", Enabled: true, Run: func(ctx context.Context) error {
		close(started)
		<-ctx.Done()
		return ctx.Err()
	}}
	scheduler, err := NewScheduler(context.Background(), store, "UTC", []ScheduledTask{task}, time.Hour, log.New(&bytes.Buffer{}, "", 0))
	if err != nil {
		t.Fatalf("NewScheduler(): %v", err)
	}
	finished := make(chan struct{})
	go func() {
		_ = scheduler.invoke(scheduler.taskCtx, task)
		close(finished)
	}()
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("task did not start")
	}
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
	defer cancel()
	if err := scheduler.Shutdown(shutdownCtx); err != nil {
		t.Fatalf("Shutdown(): %v", err)
	}
	select {
	case <-finished:
	case <-time.After(time.Second):
		t.Fatal("task did not stop after shutdown cancellation")
	}
	history, err := store.SchedulerHistory(context.Background(), task.ID, 10)
	if err != nil || len(history) != 1 || history[0].Status != "interrupted" || history[0].Error != nil {
		t.Fatalf("shutdown history = %+v, %v", history, err)
	}
}
