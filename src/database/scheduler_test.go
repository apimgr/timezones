package database

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"
)

func TestSchedulerPersistenceLifecycle(t *testing.T) {
	store := openOperatorTestStore(t)
	ctx := context.Background()
	if err := store.Ping(ctx); err != nil {
		t.Fatal(err)
	}
	task := SchedulerTask{ID: "cleanup", Name: "Cleanup", Enabled: true, Schedule: "0 * * * *"}
	if err := store.UpsertSchedulerTask(ctx, task); err != nil {
		t.Fatal(err)
	}
	started := time.Date(2026, 11, 26, 12, 0, 0, 0, time.UTC)
	runID, err := store.BeginSchedulerRun(ctx, task.ID, started)
	if err != nil {
		t.Fatal(err)
	}
	if err := store.FinishSchedulerRun(ctx, runID, task.ID, "success", "", started, started.Add(250*time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	if err := store.FinishSchedulerRun(ctx, runID, task.ID, "unknown", "", started, started); err == nil {
		t.Fatal("invalid run status accepted")
	}
	if err := store.SetSchedulerNextRun(ctx, task.ID, started.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := store.SetSchedulerEnabled(ctx, task.ID, false); err != nil {
		t.Fatal(err)
	}
	if err := store.SetSchedulerEnabled(ctx, "missing", false); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("missing task error = %v", err)
	}
	if err := store.RecordSchedulerAudit(ctx, "task.updated", task.ID, nil); err != nil {
		t.Fatal(err)
	}
	if err := store.RecordSchedulerAudit(ctx, "", task.ID, nil); err == nil {
		t.Fatal("empty audit action accepted")
	}
	if err := store.UpsertSchedulerTask(ctx, task); err != nil {
		t.Fatal(err)
	}
	if _, err := store.BeginSchedulerRun(ctx, task.ID, started.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	ids, err := store.RecoverSchedulerRuns(ctx)
	if err != nil || len(ids) != 1 || ids[0] != task.ID {
		t.Fatalf("recovered task ids = %v, %v", ids, err)
	}
	tasks, err := store.SchedulerTasks(ctx)
	if err != nil || len(tasks) != 1 || tasks[0].LastStatus == nil || *tasks[0].LastStatus != "interrupted" {
		t.Fatalf("scheduler tasks = %#v, %v", tasks, err)
	}
	history, err := store.SchedulerHistory(ctx, task.ID, 0)
	if err != nil || len(history) != 2 {
		t.Fatalf("scheduler history = %#v, %v", history, err)
	}
}

func TestPingChecksWriteHandle(t *testing.T) {
	store := openOperatorTestStore(t)
	if err := store.writeDB.Close(); err != nil {
		t.Fatal(err)
	}
	if err := store.Ping(context.Background()); err == nil {
		t.Fatal("Ping() succeeded after the write handle was closed")
	}
	_ = store.readDB.Close()
}

func TestRequestMetricsBatchingAndRefresh(t *testing.T) {
	store := openOperatorTestStore(t)
	ctx := context.Background()
	now := time.Now().UTC()
	store.RecordHTTPRequest(now)
	store.RecordHTTPRequest(now.Add(time.Minute))
	if total, rolling := store.CachedRequestMetrics(); total != 2 || rolling != 2 {
		t.Fatalf("pending metrics = %d/%d", total, rolling)
	}
	if err := store.FlushRequestMetrics(ctx); err != nil {
		t.Fatal(err)
	}
	if err := store.RefreshRequestMetrics(ctx); err != nil {
		t.Fatal(err)
	}
	if total, rolling := store.CachedRequestMetrics(); total != 2 || rolling != 2 {
		t.Fatalf("persisted metrics = %d/%d", total, rolling)
	}
	if err := store.FlushRequestMetrics(ctx); err != nil {
		t.Fatal(err)
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	store.RecordHTTPRequest(now.Add(-48 * time.Hour))
	if err := store.FlushRequestMetrics(canceled); err == nil {
		t.Fatal("flush with canceled context succeeded")
	}
	if total, _ := store.CachedRequestMetrics(); total != 3 {
		t.Fatalf("failed flush lost pending metrics: total=%d", total)
	}
	if err := store.FlushRequestMetrics(ctx); err != nil {
		t.Fatal(err)
	}
	if err := store.RefreshRequestMetrics(ctx); err != nil {
		t.Fatal(err)
	}
	if total, rolling := store.CachedRequestMetrics(); total != 3 || rolling != 2 {
		t.Fatalf("final metrics = %d/%d", total, rolling)
	}
}
