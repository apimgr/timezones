package scheduler

import (
	"context"
	"errors"
	"fmt"
	"log"
	"runtime/debug"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	_ "time/tzdata"

	"github.com/apimgr/timezones/src/database"
)

// ScheduledTask describes a built-in task and its configured schedule.
type ScheduledTask struct {
	ID          string
	Name        string
	Schedule    string
	Enabled     bool
	RetryOnFail bool
	RetryDelay  time.Duration
	Timeout     time.Duration
	Run         func(context.Context) error
}

// Scheduler runs configured in-process tasks and persists every invocation.
type Scheduler struct {
	store       *database.Store
	tasks       map[string]ScheduledTask
	schedules   map[string]scheduleSpec
	nextRuns    map[string]time.Time
	recovery    []string
	location    *time.Location
	catchUp     time.Duration
	logger      *log.Logger
	ctx         context.Context
	cancel      context.CancelFunc
	taskCtx     context.Context
	cancelTasks context.CancelFunc
	mu          sync.Mutex
	active      sync.WaitGroup
	running     map[string]bool
	started     bool
	closed      bool
}

// NewScheduler registers task definitions, persists their current configuration, and prepares recovery.
func NewScheduler(ctx context.Context, store *database.Store, timezone string, tasks []ScheduledTask, catchUpWindow time.Duration, logger *log.Logger) (*Scheduler, error) {
	if store == nil {
		return nil, errors.New("scheduler database is unavailable")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if logger == nil {
		logger = log.Default()
	}
	if catchUpWindow <= 0 {
		catchUpWindow = time.Hour
	}

	location, err := time.LoadLocation(timezone)
	if err != nil {
		logger.Printf("WARN invalid server.scheduler.timezone %q, using America/New_York", timezone)
		location, err = time.LoadLocation("America/New_York")
		if err != nil {
			logger.Printf("WARN default scheduler timezone unavailable, using UTC")
			location = time.UTC
		}
	}

	taskMap := make(map[string]ScheduledTask, len(tasks))
	scheduleMap := make(map[string]scheduleSpec, len(tasks))
	for _, task := range tasks {
		if task.ID == "" || task.Name == "" || task.Schedule == "" || task.Run == nil {
			return nil, errors.New("invalid scheduled task definition")
		}
		if _, exists := taskMap[task.ID]; exists {
			return nil, fmt.Errorf("duplicate scheduled task %q", task.ID)
		}
		spec, err := parseSchedule(task.Schedule)
		if err != nil {
			return nil, fmt.Errorf("invalid schedule for task %q: %w", task.ID, err)
		}
		taskMap[task.ID] = task
		scheduleMap[task.ID] = spec
	}

	persisted, err := store.SchedulerTasks(ctx)
	if err != nil {
		return nil, fmt.Errorf("load scheduler state: %w", err)
	}
	prior := make(map[string]database.SchedulerTask, len(persisted))
	for _, entry := range persisted {
		prior[entry.ID] = entry
	}

	for _, task := range tasks {
		if err := store.UpsertSchedulerTask(ctx, database.SchedulerTask{
			ID: task.ID, Name: task.Name, Enabled: task.Enabled, Schedule: task.Schedule,
		}); err != nil {
			return nil, fmt.Errorf("persist scheduler task %q: %w", task.ID, err)
		}
	}

	interrupted, err := store.RecoverSchedulerRuns(ctx)
	if err != nil {
		return nil, fmt.Errorf("recover scheduler state: %w", err)
	}
	interruptedSet := make(map[string]bool, len(interrupted))
	for _, id := range interrupted {
		if task, ok := taskMap[id]; ok && task.Enabled {
			interruptedSet[id] = true
		}
	}

	schedulerCtx, cancel := context.WithCancel(ctx)
	taskCtx, cancelTasks := context.WithCancel(context.Background())
	s := &Scheduler{
		store: store, tasks: taskMap, schedules: scheduleMap, nextRuns: make(map[string]time.Time, len(tasks)),
		location: location, catchUp: catchUpWindow, logger: logger, ctx: schedulerCtx, cancel: cancel,
		taskCtx: taskCtx, cancelTasks: cancelTasks, running: make(map[string]bool),
	}
	now := time.Now().UTC()
	for _, task := range tasks {
		if !task.Enabled {
			continue
		}
		old, existed := prior[task.ID]
		if interruptedSet[task.ID] {
			s.recovery = append(s.recovery, task.ID)
			s.nextRuns[task.ID] = nextScheduled(scheduleMap[task.ID], now, location)
			continue
		}
		if existed && old.Schedule == task.Schedule && old.NextRun != nil {
			next := time.Unix(*old.NextRun, 0).UTC()
			if next.After(now) {
				s.nextRuns[task.ID] = next
				continue
			}
			if now.Sub(next) <= catchUpWindow {
				s.recovery = append(s.recovery, task.ID)
				s.nextRuns[task.ID] = nextScheduled(scheduleMap[task.ID], now, location)
				continue
			}
		}
		s.nextRuns[task.ID] = nextScheduled(scheduleMap[task.ID], now, location)
	}
	sort.SliceStable(s.recovery, func(i, j int) bool {
		return recoveryTime(s.recovery[i], prior).Before(recoveryTime(s.recovery[j], prior))
	})
	return s, nil
}

func recoveryTime(id string, prior map[string]database.SchedulerTask) time.Time {
	entry := prior[id]
	if entry.NextRun != nil {
		return time.Unix(*entry.NextRun, 0)
	}
	if entry.LastRun != nil {
		return time.Unix(*entry.LastRun, 0)
	}
	return time.Time{}
}

// Start begins scheduled execution without blocking server startup.
func (s *Scheduler) Start() {
	s.mu.Lock()
	if s.started || s.closed {
		s.mu.Unlock()
		return
	}
	s.started = true
	ids := make([]string, 0, len(s.tasks))
	for id, task := range s.tasks {
		ids = append(ids, id)
		if !task.Enabled {
			continue
		}
		if next, ok := s.nextRuns[id]; ok {
			if err := s.store.SetSchedulerNextRun(context.Background(), id, next); err != nil {
				s.logger.Printf("WARN scheduler next run state update failed task=%s: %v", id, err)
			}
		}
	}
	sort.Strings(ids)
	recovery := append([]string(nil), s.recovery...)
	s.mu.Unlock()
	s.logger.Printf("INFO scheduler started tasks=%v", ids)
	go s.loop()
	if len(recovery) != 0 {
		go func() {
			for _, id := range recovery {
				if s.ctx.Err() != nil {
					return
				}
				task, ok := s.tasks[id]
				if ok {
					_ = s.invoke(s.taskCtx, task)
				}
			}
		}()
	}
}

// IsRunning reports whether the scheduler loop has started and has not been shut down.
func (s *Scheduler) IsRunning() bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.started && !s.closed
}

func (s *Scheduler) loop() {
	for {
		s.mu.Lock()
		if s.closed {
			s.mu.Unlock()
			return
		}
		var next time.Time
		for _, candidate := range s.nextRuns {
			if next.IsZero() || candidate.Before(next) {
				next = candidate
			}
		}
		s.mu.Unlock()
		if next.IsZero() {
			<-s.ctx.Done()
			return
		}
		delay := time.Until(next)
		if delay < 0 {
			delay = 0
		}
		timer := time.NewTimer(delay)
		select {
		case <-s.ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
		s.runDue(time.Now().UTC())
	}
}

func (s *Scheduler) runDue(now time.Time) {
	type dueTask struct {
		id      string
		task    ScheduledTask
		next    time.Time
		oldNext time.Time
	}
	var due []dueTask
	s.mu.Lock()
	for id, next := range s.nextRuns {
		if !next.After(now) {
			task := s.tasks[id]
			nextRun := nextScheduled(s.schedules[id], now, s.location)
			s.nextRuns[id] = nextRun
			due = append(due, dueTask{id: id, task: task, next: nextRun, oldNext: next})
		}
	}
	s.mu.Unlock()
	sort.Slice(due, func(i, j int) bool {
		if due[i].oldNext.Equal(due[j].oldNext) {
			return due[i].id < due[j].id
		}
		return due[i].oldNext.Before(due[j].oldNext)
	})
	for _, item := range due {
		if err := s.store.SetSchedulerNextRun(context.Background(), item.id, item.next); err != nil {
			s.logger.Printf("WARN scheduler next run state update failed task=%s: %v", item.id, err)
		}
		go func(task ScheduledTask) { _ = s.invoke(s.taskCtx, task) }(item.task)
	}
}

// Shutdown stops new executions and waits for running tasks to finish.
func (s *Scheduler) Shutdown(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}
	waitCtx, waitCancel := context.WithTimeout(ctx, 30*time.Second)
	defer waitCancel()
	s.mu.Lock()
	s.closed = true
	s.cancel()
	s.mu.Unlock()
	wait := make(chan struct{})
	go func() {
		s.active.Wait()
		close(wait)
	}()
	select {
	case <-wait:
		s.cancelTasks()
	case <-waitCtx.Done():
		s.logger.Printf("WARN scheduler shutdown timed out; active tasks will be marked interrupted")
		s.cancelTasks()
		return nil
	}
	return nil
}

func (s *Scheduler) invoke(parent context.Context, task ScheduledTask) (runErr error) {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return context.Canceled
	}
	if s.running[task.ID] {
		s.mu.Unlock()
		s.logger.Printf("DEBUG scheduler task %s skipped because an earlier run is still active", task.ID)
		return nil
	}
	s.running[task.ID] = true
	s.active.Add(1)
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.running, task.ID)
		s.mu.Unlock()
		s.active.Done()
	}()

	started := time.Now().UTC()
	runID, err := s.store.BeginSchedulerRun(parent, task.ID, started)
	if err != nil {
		return fmt.Errorf("persist task start: %w", err)
	}
	timeout := task.Timeout
	if timeout <= 0 {
		timeout = time.Hour
	}
	ctx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()
	defer func() {
		if recovered := recover(); recovered != nil {
			runErr = fmt.Errorf("task panic: %v", recovered)
			s.logger.Printf("ERROR scheduler task %s panicked: %v\n%s", task.ID, recovered, debug.Stack())
		}
		status := "success"
		if runErr != nil {
			status = "failed"
		}
		if s.taskCtx.Err() != nil {
			status = "interrupted"
		}
		message := errorString(runErr)
		if status == "interrupted" {
			message = ""
		}
		finished := time.Now().UTC()
		if finishErr := s.store.FinishSchedulerRun(context.Background(), runID, task.ID, status, message, started, finished); finishErr != nil {
			s.logger.Printf("ERROR scheduler task %s state update failed: %v", task.ID, finishErr)
		}
		action := "scheduler.task_run_succeeded"
		if status == "failed" {
			action = "scheduler.task_run_failed"
		}
		if status == "interrupted" {
			action = "scheduler.task_run_interrupted"
		}
		if auditErr := s.store.RecordSchedulerAudit(context.Background(), action, task.ID, map[string]string{"status": status, "error": message}); auditErr != nil {
			s.logger.Printf("ERROR scheduler task %s audit update failed: %v", task.ID, auditErr)
		}
		if runErr == nil {
			s.logger.Printf("DEBUG scheduler task %s succeeded", task.ID)
		} else if task.RetryOnFail {
			s.logger.Printf("ERROR scheduler task %s exhausted retries: %v", task.ID, runErr)
		} else {
			s.logger.Printf("WARN scheduler task %s failed: %v", task.ID, runErr)
		}
	}()
	if err := ctx.Err(); err != nil {
		return err
	}
	runErr = safeTaskRun(ctx, task)
	if runErr != nil && task.RetryOnFail {
		delay := task.RetryDelay
		if delay <= 0 {
			delay = 5 * time.Minute
		}
		for attempt := 0; attempt < 3 && runErr != nil; attempt++ {
			timer := time.NewTimer(delay * time.Duration(1<<uint(attempt)))
			select {
			case <-ctx.Done():
				timer.Stop()
				return ctx.Err()
			case <-timer.C:
			}
			runErr = safeTaskRun(ctx, task)
		}
	}
	return runErr
}

func errorString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

func safeTaskRun(ctx context.Context, task ScheduledTask) (runErr error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			runErr = fmt.Errorf("task panic: %v", recovered)
		}
	}()
	return task.Run(ctx)
}

type scheduleSpec struct {
	interval time.Duration
	minute   cronField
	hour     cronField
	day      cronField
	month    cronField
	weekday  cronField
}

type cronField struct {
	values []bool
	any    bool
}

var monthNames = map[string]int{"jan": 1, "feb": 2, "mar": 3, "apr": 4, "may": 5, "jun": 6, "jul": 7, "aug": 8, "sep": 9, "oct": 10, "nov": 11, "dec": 12}
var weekdayNames = map[string]int{"sun": 0, "mon": 1, "tue": 2, "wed": 3, "thu": 4, "fri": 5, "sat": 6}

func parseSchedule(value string) (scheduleSpec, error) {
	value = strings.TrimSpace(value)
	switch strings.ToLower(value) {
	case "@hourly":
		value = "0 * * * *"
	case "@daily", "@midnight":
		value = "0 0 * * *"
	case "@weekly":
		value = "0 0 * * 0"
	case "@monthly":
		value = "0 0 1 * *"
	case "@yearly", "@annually":
		value = "0 0 1 1 *"
	default:
		if strings.HasPrefix(strings.ToLower(value), "@every ") {
			fields := strings.Fields(value)
			if len(fields) != 2 {
				return scheduleSpec{}, errors.New("@every requires one duration")
			}
			interval, err := time.ParseDuration(fields[1])
			if err != nil || interval < 10*time.Second {
				return scheduleSpec{}, errors.New("@every duration must be at least 10s")
			}
			return scheduleSpec{interval: interval}, nil
		}
	}
	fields := strings.Fields(value)
	if len(fields) != 5 {
		return scheduleSpec{}, errors.New("cron schedule must have five fields")
	}
	minute, err := parseCronField(fields[0], 0, 59, nil, false)
	if err != nil {
		return scheduleSpec{}, fmt.Errorf("minute: %w", err)
	}
	hour, err := parseCronField(fields[1], 0, 23, nil, false)
	if err != nil {
		return scheduleSpec{}, fmt.Errorf("hour: %w", err)
	}
	day, err := parseCronField(fields[2], 1, 31, nil, false)
	if err != nil {
		return scheduleSpec{}, fmt.Errorf("day: %w", err)
	}
	month, err := parseCronField(fields[3], 1, 12, monthNames, false)
	if err != nil {
		return scheduleSpec{}, fmt.Errorf("month: %w", err)
	}
	weekday, err := parseCronField(fields[4], 0, 7, weekdayNames, true)
	if err != nil {
		return scheduleSpec{}, fmt.Errorf("weekday: %w", err)
	}
	return scheduleSpec{minute: minute, hour: hour, day: day, month: month, weekday: weekday}, nil
}

func parseCronField(raw string, minimum, maximum int, names map[string]int, sundaySeven bool) (cronField, error) {
	field := cronField{values: make([]bool, maximum+1), any: raw == "*"}
	if raw == "" {
		return cronField{}, errors.New("empty field")
	}
	for _, item := range strings.Split(strings.ToLower(raw), ",") {
		if item == "" {
			return cronField{}, errors.New("empty list item")
		}
		base, stepText, hasStep := strings.Cut(item, "/")
		step := 1
		if hasStep {
			parsed, err := strconv.Atoi(stepText)
			if err != nil || parsed < 1 {
				return cronField{}, errors.New("step must be a positive integer")
			}
			step = parsed
		}
		start, end := minimum, maximum
		if base != "*" {
			parts := strings.Split(base, "-")
			if len(parts) > 2 {
				return cronField{}, errors.New("invalid range")
			}
			var err error
			start, err = cronFieldNumber(parts[0], names)
			if err != nil {
				return cronField{}, err
			}
			end = start
			if len(parts) == 2 {
				end, err = cronFieldNumber(parts[1], names)
				if err != nil {
					return cronField{}, err
				}
			} else if hasStep {
				end = maximum
			}
		}
		if start < minimum || start > maximum || end < minimum || end > maximum || start > end {
			return cronField{}, errors.New("value outside allowed range")
		}
		for number := start; number <= end; number += step {
			value := number
			if sundaySeven && value == 7 {
				value = 0
			}
			field.values[value] = true
		}
	}
	return field, nil
}

func cronFieldNumber(value string, names map[string]int) (int, error) {
	if number, ok := names[value]; ok {
		return number, nil
	}
	number, err := strconv.Atoi(value)
	if err != nil {
		return 0, errors.New("invalid field value")
	}
	return number, nil
}

func nextScheduled(spec scheduleSpec, after time.Time, location *time.Location) time.Time {
	if spec.interval > 0 {
		return after.Add(spec.interval).UTC()
	}
	if location == nil {
		location = time.UTC
	}
	candidate := after.UTC().Truncate(time.Minute).Add(time.Minute).In(location)
	const searchMinutes = 6 * 366 * 24 * 60
	for minute := 0; minute < searchMinutes; minute++ {
		if scheduleMatches(spec, candidate) {
			return candidate.UTC()
		}
		candidate = candidate.Add(time.Minute)
	}
	return time.Time{}
}

func scheduleMatches(spec scheduleSpec, candidate time.Time) bool {
	if !spec.minute.values[candidate.Minute()] || !spec.hour.values[candidate.Hour()] || !spec.month.values[int(candidate.Month())] {
		return false
	}
	dayMatch := spec.day.values[candidate.Day()]
	weekdayMatch := spec.weekday.values[int(candidate.Weekday())]
	switch {
	case spec.day.any && spec.weekday.any:
		return true
	case spec.day.any:
		return weekdayMatch
	case spec.weekday.any:
		return dayMatch
	default:
		return dayMatch || weekdayMatch
	}
}

// BuiltinSchedulerTasks returns mandatory built-ins with schedules taken from server.scheduler.tasks.
func BuiltinSchedulerTasks(config map[string]any, handlers map[string]func(context.Context) error) []ScheduledTask {
	defaults := map[string]string{
		"ssl_renewal": "0 3 * * *", "geoip_update": "0 3 * * 0", "blocklist_update": "0 4 * * *",
		"security_cleanup": "30 3 * * *", "keyserver_retry": "@every 15m", "cve_update": "0 5 * * *",
		"update_check": "0 6 * * *", "token_cleanup": "@every 15m", "log_rotation": "0 0 * * *",
		"backup_daily": "0 2 * * *", "backup_hourly": "@hourly", "disk_check": "@every 5m",
		"database_check": "@every 1m", "healthcheck_self": "@every 5m", "tor_health": "@every 10m",
		"i2p_health": "@every 10m", "metrics_refresh": "@every 1m",
	}
	disabled := map[string]bool{"backup_hourly": true}
	critical := map[string]bool{
		"ssl_renewal": true, "security_cleanup": true, "keyserver_retry": true,
		"token_cleanup": true, "log_rotation": true, "healthcheck_self": true,
		"tor_health": true, "i2p_health": true,
	}
	tasksConfig, _ := config["tasks"].(map[string]any)
	ids := make([]string, 0, len(defaults))
	for id := range defaults {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	tasks := make([]ScheduledTask, 0, len(ids))
	for _, id := range ids {
		handler := handlers[id]
		if handler == nil {
			continue
		}
		task := ScheduledTask{ID: id, Name: id, Schedule: defaults[id], Enabled: !disabled[id], Run: handler, RetryDelay: 5 * time.Minute}
		if override, ok := tasksConfig[id].(map[string]any); ok {
			if value, ok := override["schedule"].(string); ok && value != "" {
				task.Schedule = value
			}
			if value, ok := override["enabled"].(bool); ok {
				task.Enabled = value
			}
			if value, ok := override["retry_on_fail"].(bool); ok {
				task.RetryOnFail = value
			}
			if value, ok := override["retry_delay"].(string); ok {
				if duration, err := time.ParseDuration(value); err == nil {
					task.RetryDelay = duration
				}
			}
			if value, ok := override["timeout"].(string); ok {
				if duration, err := time.ParseDuration(value); err == nil && duration > 0 {
					task.Timeout = duration
				}
			}
		}
		if task.Timeout <= 0 {
			task.Timeout = time.Hour
		}
		if critical[id] {
			task.Enabled = true
		}
		tasks = append(tasks, task)
	}
	return tasks
}
