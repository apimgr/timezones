package database

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"
)

// Ping verifies the database connection used by scheduler health checks.
func (s *Store) Ping(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	const timeout = 5 * time.Second
	if err := s.ReadWithTimeout(ctx, timeout, func(readCtx context.Context, db *sql.DB) error {
		var value int
		return db.QueryRowContext(readCtx, "SELECT 1").Scan(&value)
	}); err != nil {
		return err
	}
	writeCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	return s.WriteWithTimeout(writeCtx, timeout, func(tx *sql.Tx) error {
		var value int
		return tx.QueryRowContext(writeCtx, "SELECT 1").Scan(&value)
	})
}

// UpsertSchedulerTask stores the configured definition without discarding its run history.
func (s *Store) UpsertSchedulerTask(ctx context.Context, task SchedulerTask) error {
	if task.ID == "" || task.Name == "" || task.Schedule == "" {
		return errors.New("scheduler task requires an id, name, and schedule")
	}
	return s.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "INSERT INTO "+TableName(s.driver, "scheduler_tasks")+"(id,name,enabled,schedule) VALUES(?,?,?,?) ON CONFLICT(id) DO UPDATE SET name=excluded.name,enabled=excluded.enabled,schedule=excluded.schedule,next_run=CASE WHEN excluded.enabled=0 THEN NULL ELSE next_run END", task.ID, task.Name, task.Enabled, task.Schedule)
		return err
	})
}

// SchedulerTasks returns persisted task definitions in stable ID order.
func (s *Store) SchedulerTasks(ctx context.Context) ([]SchedulerTask, error) {
	result := make([]SchedulerTask, 0)
	err := s.Read(ctx, func(readCtx context.Context, db *sql.DB) error {
		rows, err := db.QueryContext(readCtx, "SELECT id,name,enabled,schedule,last_run,next_run,last_status,last_error,run_count,fail_count FROM "+TableName(s.driver, "scheduler_tasks")+" ORDER BY id")
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var task SchedulerTask
			var enabled int
			var lastRun, nextRun sql.NullInt64
			var lastStatus, lastError sql.NullString
			if err := rows.Scan(&task.ID, &task.Name, &enabled, &task.Schedule, &lastRun, &nextRun, &lastStatus, &lastError, &task.RunCount, &task.FailCount); err != nil {
				return err
			}
			task.Enabled = enabled != 0
			if lastRun.Valid {
				task.LastRun = &lastRun.Int64
			}
			if nextRun.Valid {
				task.NextRun = &nextRun.Int64
			}
			if lastStatus.Valid {
				task.LastStatus = &lastStatus.String
			}
			if lastError.Valid {
				task.LastError = &lastError.String
			}
			result = append(result, task)
		}
		return rows.Err()
	})
	return result, err
}

// SchedulerHistory returns the newest run records for one task.
func (s *Store) SchedulerHistory(ctx context.Context, taskID string, limit int) ([]SchedulerRun, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	result := make([]SchedulerRun, 0)
	err := s.Read(ctx, func(readCtx context.Context, db *sql.DB) error {
		rows, err := db.QueryContext(readCtx, "SELECT id,task_id,started_at,finished_at,status,error,duration_ms FROM "+TableName(s.driver, "scheduler_history")+" WHERE task_id=? ORDER BY started_at DESC,id DESC LIMIT ?", taskID, limit)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var run SchedulerRun
			var finished, duration sql.NullInt64
			var message sql.NullString
			if err := rows.Scan(&run.ID, &run.TaskID, &run.StartedAt, &finished, &run.Status, &message, &duration); err != nil {
				return err
			}
			if finished.Valid {
				run.FinishedAt = &finished.Int64
			}
			if message.Valid {
				run.Error = &message.String
			}
			if duration.Valid {
				run.DurationMS = &duration.Int64
			}
			result = append(result, run)
		}
		return rows.Err()
	})
	return result, err
}

// SetSchedulerNextRun stores the scheduler's next calculated execution time.
func (s *Store) SetSchedulerNextRun(ctx context.Context, taskID string, next time.Time) error {
	return s.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "UPDATE "+TableName(s.driver, "scheduler_tasks")+" SET next_run=? WHERE id=?", next.UTC().Unix(), taskID)
		return err
	})
}

// SetSchedulerEnabled updates persisted state after the maintenance CLI changes configuration.
func (s *Store) SetSchedulerEnabled(ctx context.Context, taskID string, enabled bool) error {
	return s.Write(ctx, func(tx *sql.Tx) error {
		result, err := tx.ExecContext(ctx, "UPDATE "+TableName(s.driver, "scheduler_tasks")+" SET enabled=?,next_run=CASE WHEN ?=0 THEN NULL ELSE next_run END WHERE id=?", enabled, enabled, taskID)
		if err != nil {
			return err
		}
		count, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if count == 0 {
			return sql.ErrNoRows
		}
		return nil
	})
}

// RecordSchedulerAudit writes an auditable CLI scheduler event without task secrets.
func (s *Store) RecordSchedulerAudit(ctx context.Context, action, taskID string, details map[string]string) error {
	if action == "" || taskID == "" {
		return errors.New("scheduler audit event requires an action and task")
	}
	if details == nil {
		details = map[string]string{}
	}
	details["task_id"] = taskID
	details["source"] = "cli"
	encoded, err := json.Marshal(details)
	if err != nil {
		return err
	}
	return s.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "INSERT INTO "+TableName(s.driver, "audit_log")+"(level,category,action,target_type,target_id,details,success) VALUES('info','scheduler',?,'scheduler_task',?,?,1)", action, taskID, string(encoded))
		return err
	})
}

// RecoverSchedulerRuns marks executions interrupted by a process exit and returns their task IDs.
func (s *Store) RecoverSchedulerRuns(ctx context.Context) ([]string, error) {
	ids := make([]string, 0)
	err := s.Write(ctx, func(tx *sql.Tx) error {
		table := TableName(s.driver, "scheduler_history")
		rows, err := tx.QueryContext(ctx, "SELECT DISTINCT task_id FROM "+table+" WHERE status='running'")
		if err != nil {
			return err
		}
		for rows.Next() {
			var id string
			if err = rows.Scan(&id); err != nil {
				_ = rows.Close()
				return err
			}
			ids = append(ids, id)
		}
		if err = rows.Err(); err != nil {
			_ = rows.Close()
			return err
		}
		if err = rows.Close(); err != nil {
			return err
		}
		now := time.Now().UTC().Unix()
		if _, err = tx.ExecContext(ctx, "UPDATE "+table+" SET status='interrupted',finished_at=?,error=NULL WHERE status='running'", now); err != nil {
			return err
		}
		tasks := TableName(s.driver, "scheduler_tasks")
		for _, id := range ids {
			if _, err = tx.ExecContext(ctx, "UPDATE "+tasks+" SET last_status='interrupted' WHERE id=?", id); err != nil {
				return err
			}
		}
		return nil
	})
	return ids, err
}

// BeginSchedulerRun persists the running state before a task is invoked.
func (s *Store) BeginSchedulerRun(ctx context.Context, taskID string, started time.Time) (int64, error) {
	var id int64
	err := s.Write(ctx, func(tx *sql.Tx) error {
		result, err := tx.ExecContext(ctx, "INSERT INTO "+TableName(s.driver, "scheduler_history")+"(task_id,started_at,status) VALUES(?,?,'running')", taskID, started.UTC().Unix())
		if err != nil {
			return err
		}
		id, err = result.LastInsertId()
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, "UPDATE "+TableName(s.driver, "scheduler_tasks")+" SET last_run=?,last_status='running' WHERE id=?", started.UTC().Unix(), taskID)
		return err
	})
	return id, err
}

// FinishSchedulerRun commits the terminal run status and task counters.
func (s *Store) FinishSchedulerRun(ctx context.Context, runID int64, taskID, status, message string, started, finished time.Time) error {
	if status != "success" && status != "failed" && status != "interrupted" {
		return errors.New("invalid scheduler run status")
	}
	var errorValue any
	if message != "" {
		errorValue = message
	}
	duration := finished.Sub(started).Milliseconds()
	if duration < 0 {
		duration = 0
	}
	return s.Write(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "UPDATE "+TableName(s.driver, "scheduler_history")+" SET finished_at=?,status=?,error=?,duration_ms=? WHERE id=?", finished.UTC().Unix(), status, errorValue, duration, runID); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, "UPDATE "+TableName(s.driver, "scheduler_tasks")+" SET last_status=?,last_error=CASE WHEN ?='interrupted' THEN last_error ELSE ? END,run_count=run_count+?,fail_count=fail_count+? WHERE id=?", status, status, errorValue, boolInt(status == "success"), boolInt(status == "failed"), taskID)
		return err
	})
}

func boolInt(value bool) int {
	if value {
		return 1
	}
	return 0
}
