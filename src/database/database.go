// Package database owns persistent server state and its database handles.
package database

import (
	"context"
	cryptorand "crypto/rand"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	mathrand "math/rand/v2"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	_ "github.com/tursodatabase/libsql-client-go/libsql"
	_ "modernc.org/sqlite"
)

const (
	DefaultMaxOpen     = 25
	DefaultMaxIdle     = 5
	WriteTimeout       = 10 * time.Second
	ReadTimeout        = 5 * time.Second
	ComplexReadTimeout = 15 * time.Second
	TransactionTimeout = 30 * time.Second
)

// Pool controls the remote pool and local SQLite reader pool.
type Pool struct {
	MaxOpen, MaxIdle         int
	MaxLifetime, MaxIdleTime time.Duration
}

// Options contains normalized settings. InitialSecrets are legacy file values imported before random defaults are generated.
type Options struct {
	Driver, URL, Path, Token string
	DBDir                    string
	Pool                     Pool
	InitialSecrets           []Secret
	MirrorPath               string
	MirrorKey                []byte
	MirrorSyncInterval       time.Duration
	MirrorMaxAge             time.Duration
	MirrorOnDegraded         func(error)
	MirrorOnRecovered        func(int)
	MirrorOnConflict         func(MirrorConflict)
}

// Store keeps the write and read handles private so callers cannot route writes to readers.
type Store struct {
	writeDB, readDB    *sql.DB
	driver, path       string
	mirror             *MirrorEngine
	mirrorCancel       context.CancelFunc
	usageMu            sync.Mutex
	tokenUsage         map[string]tokenUsageUpdate
	usageStop          chan struct{}
	usageDone          chan struct{}
	requestMetricsMu   sync.Mutex
	requestMetricsIOMu sync.Mutex
	requestPending     int64
	requestBuckets     map[int64]int64
	requestStatsMu     sync.RWMutex
	requestTotal       int64
	request24h         int64
}

// SchemaMigrationError reports safe schema context without exposing driver errors or connection URLs.
type SchemaMigrationError struct {
	Table     string
	Statement string
}

func (e *SchemaMigrationError) Error() string {
	return fmt.Sprintf("schema migration failed for table %s using statement %q", e.Table, e.Statement)
}

func schemaMigrationError(table, statement string) error {
	return &SchemaMigrationError{Table: table, Statement: statement}
}

// RateLimit is the persisted sliding-window counter row.
type RateLimit struct {
	Key                    string
	Count, PreviousCount   int64
	WindowStart, UpdatedAt int64
}

// AuditEntry is an append-only operational or security event.
type AuditEntry struct {
	ID, Timestamp                          int64
	Level, Category, Action                string
	ActorIP, TargetType, TargetID, Details *string
	Success                                bool
}

// Secret is a generated application secret and its rotation metadata.
type Secret struct{ Name, Value, UpdatedAt string }

// SchedulerTask tracks one scheduled job.
type SchedulerTask struct {
	ID, Name              string
	Enabled               bool
	Schedule              string
	LastRun, NextRun      *int64
	LastStatus, LastError *string
	RunCount, FailCount   int64
}

// SchedulerRun records one execution of a scheduled job.
type SchedulerRun struct {
	ID         int64
	TaskID     string
	StartedAt  int64
	FinishedAt *int64
	Status     string
	Error      *string
	DurationMS *int64
}

// Backup records metadata for one database backup artifact.
type Backup struct {
	ID                 int64
	Filename, Filepath string
	SizeBytes          int64
	Type               string
	CreatedAt          int64
	Checksum, Notes    *string
}

// Owner is an anonymous credential owner.
type Owner struct {
	ID                    string
	CreatedAt, LastSeenAt int64
}

// APIToken stores a token hash and encrypted reveal value, never its plaintext.
type APIToken struct {
	ID, OwnerID, Kind                                  string
	Name                                               *string
	TokenHash, TokenPrefix, TokenLast4, TokenEncrypted string
	CreatedAt                                          int64
	RotatedAt, ExpiresAt, LastUsedAt, RevokedAt        *int64
	RevokedReason                                      *string
}

// TableName maps a canonical schema table or index to its backend name.
func TableName(driver, name string) string {
	if strings.EqualFold(driver, "libsql") || strings.EqualFold(driver, "turso") {
		return "srv_" + name
	}
	return name
}

// Open opens, checks, and initializes the persistent database.
func Open(ctx context.Context, opts Options) (*Store, error) {
	driver := normalizeDriver(opts.Driver)
	if driver == "" {
		driver = "sqlite"
	}
	pool := opts.Pool
	if pool.MaxOpen <= 0 {
		pool.MaxOpen = DefaultMaxOpen
	}
	if pool.MaxIdle <= 0 {
		pool.MaxIdle = DefaultMaxIdle
	}
	if pool.MaxLifetime <= 0 {
		pool.MaxLifetime = 5 * time.Minute
	}
	if pool.MaxIdleTime <= 0 {
		pool.MaxIdleTime = time.Minute
	}
	if driver == "libsql" {
		if opts.URL == "" {
			return nil, errors.New("libsql database requires a URL")
		}
		dsn, err := libSQLDSN(opts.URL, opts.Token)
		if err != nil {
			return nil, err
		}
		db, err := sql.Open("libsql", dsn)
		if err != nil {
			return nil, fmt.Errorf("open libsql database: %w", err)
		}
		configure(db, pool)
		s := &Store{writeDB: db, readDB: db, driver: driver}
		if err = ping(ctx, db); err != nil {
			if !isMirrorConnectionError(err) {
				_ = db.Close()
				return nil, err
			}
			if mirrorErr := s.openMirror(ctx, opts, true); mirrorErr != nil {
				_ = db.Close()
				return nil, fmt.Errorf("open local database mirror during remote outage: %w", mirrorErr)
			}
			s.startMirror()
			s.startUsageFlusher()
			return s, nil
		}
		if err = s.EnsureSchema(ctx); err != nil {
			_ = db.Close()
			return nil, err
		}
		if err = s.InitializeSecrets(ctx, opts.InitialSecrets...); err != nil {
			_ = db.Close()
			return nil, err
		}
		if err = s.RefreshRequestMetrics(ctx); err != nil {
			_ = db.Close()
			return nil, err
		}
		if mirrorErr := s.openMirror(ctx, opts, false); mirrorErr != nil {
			_ = db.Close()
			return nil, fmt.Errorf("open local database mirror: %w", mirrorErr)
		}
		s.startMirror()
		s.startUsageFlusher()
		return s, nil
	}
	if driver != "sqlite" {
		return nil, fmt.Errorf("unsupported database driver %q", opts.Driver)
	}
	rawPath := opts.Path
	if rawPath == "" {
		rawPath = opts.URL
	}
	if rawPath == "" {
		return nil, errors.New("sqlite database path is required")
	}
	abs, err := ResolveSQLitePath(rawPath, opts.DBDir)
	if err != nil {
		return nil, err
	}
	abs, err = resolveSQLiteTarget(abs)
	if err != nil {
		return nil, fmt.Errorf("resolve database path %q: %w", rawPath, err)
	}
	if err = os.MkdirAll(filepath.Dir(abs), 0700); err != nil {
		return nil, fmt.Errorf("create database target directory: %w", err)
	}
	if err = os.Chmod(filepath.Dir(abs), 0700); err != nil {
		return nil, fmt.Errorf("set database directory permissions: %w", err)
	}
	base := (&url.URL{Scheme: "file", Path: abs}).String() + "?_pragma=busy_timeout(10000)&_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)&_pragma=foreign_keys(1)"
	w, err := sql.Open("sqlite", base+"&_txlock=immediate")
	if err != nil {
		return nil, fmt.Errorf("open sqlite writer: %w", err)
	}
	w.SetMaxOpenConns(1)
	w.SetMaxIdleConns(1)
	w.SetConnMaxLifetime(0)
	w.SetConnMaxIdleTime(0)
	r, err := sql.Open("sqlite", base+"&_pragma=query_only(1)")
	if err != nil {
		w.Close()
		return nil, fmt.Errorf("open sqlite readers: %w", err)
	}
	r.SetMaxOpenConns(pool.MaxOpen)
	r.SetMaxIdleConns(pool.MaxIdle)
	r.SetConnMaxLifetime(pool.MaxLifetime)
	r.SetConnMaxIdleTime(pool.MaxIdleTime)
	s := &Store{writeDB: w, readDB: r, driver: driver, path: abs}
	if err = ping(ctx, w); err == nil {
		err = ping(ctx, r)
	}
	if err == nil {
		var mode string
		err = w.QueryRowContext(ctx, "PRAGMA journal_mode").Scan(&mode)
		if err == nil && !strings.EqualFold(mode, "wal") {
			err = fmt.Errorf("sqlite journal mode for %q is %q, expected wal", abs, mode)
		}
	}
	if err == nil {
		err = s.EnsureSchema(ctx)
	}
	if err == nil {
		err = s.InitializeSecrets(ctx, opts.InitialSecrets...)
	}
	if err == nil {
		err = s.RefreshRequestMetrics(ctx)
	}
	if err == nil {
		err = os.Chmod(abs, 0600)
	}
	if err != nil {
		r.Close()
		w.Close()
		return nil, err
	}
	s.startUsageFlusher()
	return s, nil
}

func (s *Store) openMirror(ctx context.Context, opts Options, remoteOffline bool) error {
	mirrorPath, err := resolveMirrorPath(opts)
	if err != nil {
		return err
	}
	mirror, err := NewMirrorEngine(ctx, MirrorOptions{
		Remote: s.writeDB, LocalPath: mirrorPath, EncryptionKey: opts.MirrorKey,
		SyncInterval: opts.MirrorSyncInterval, MaxAge: opts.MirrorMaxAge,
		OnDegraded: opts.MirrorOnDegraded, OnRecovered: opts.MirrorOnRecovered, OnConflict: opts.MirrorOnConflict,
	})
	if err != nil {
		return err
	}
	if err := os.Chmod(mirrorPath, 0600); err != nil {
		_ = mirror.Close()
		return fmt.Errorf("set database mirror permissions: %w", err)
	}
	if remoteOffline {
		ready := mirror.hasCompleteSnapshot(ctx)
		var tables []mirrorTable
		if ready {
			tables = make([]mirrorTable, 0, len(mirror.tables))
			for _, expected := range mirror.tables {
				table, inspectErr := mirror.inspectTable(ctx, mirror.local, expected.name)
				if inspectErr != nil {
					ready = false
					break
				}
				tables = append(tables, table)
			}
		}
		if ready {
			mirror.tables = orderedMirrorTables(tables)
			if err := mirror.ensureLocalTriggers(ctx); err != nil {
				ready = false
			}
		}
		if ready {
			mirror.setStatus(MirrorDegraded)
		} else {
			mirror.tables = nil
			mirror.setStatus(MirrorMaintenance)
		}
	}
	s.mirror = mirror
	return nil
}

func (s *Store) startMirror() {
	mirrorCtx, cancelMirror := context.WithCancel(context.Background())
	s.mirrorCancel = cancelMirror
	s.mirror.Start(mirrorCtx)
}
func normalizeDriver(s string) string {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "", "sqlite", "sqlite2", "sqlite3":
		return "sqlite"
	case "libsql", "turso":
		return "libsql"
	default:
		return strings.ToLower(s)
	}
}

func resolveMirrorPath(opts Options) (string, error) {
	path := opts.MirrorPath
	if path == "" {
		if opts.DBDir == "" {
			return "", errors.New("remote database mirror path or database directory is required")
		}
		path = filepath.Join(opts.DBDir, "cache.db")
	}
	abs, err := ResolveSQLitePath(path, opts.DBDir)
	if err != nil {
		return "", fmt.Errorf("resolve database mirror path: %w", err)
	}
	abs, err = resolveSQLiteTarget(abs)
	if err != nil {
		return "", fmt.Errorf("resolve database mirror target: %w", err)
	}
	if err := os.MkdirAll(filepath.Dir(abs), 0700); err != nil {
		return "", fmt.Errorf("create database mirror directory: %w", err)
	}
	if err := os.Chmod(filepath.Dir(abs), 0700); err != nil {
		return "", fmt.Errorf("set database mirror directory permissions: %w", err)
	}
	return abs, nil
}

// ResolveSQLitePath converts a SQLite path or file URL into one absolute path.
// Relative locations are interpreted under dbDir when it is provided.
func ResolveSQLitePath(raw, dbDir string) (string, error) {
	if raw == "" {
		return "", errors.New("sqlite database path is required")
	}
	path := raw
	if strings.HasPrefix(strings.ToLower(raw), "file:") {
		u, err := url.Parse(raw)
		if err != nil {
			return "", fmt.Errorf("invalid SQLite database URL: %w", err)
		}
		if !strings.EqualFold(u.Scheme, "file") || u.Host != "" {
			return "", errors.New("SQLite file URL must not include a host")
		}
		if u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
			return "", errors.New("SQLite database URL must not include query parameters or a fragment")
		}
		path = u.Path
		if path == "" {
			return "", errors.New("SQLite file URL has an empty path")
		}
	} else if strings.ContainsAny(raw, "?#") {
		return "", errors.New("SQLite database path must not include query parameters or a fragment")
	}
	if !filepath.IsAbs(path) {
		base := dbDir
		if base == "" {
			var err error
			base, err = os.Getwd()
			if err != nil {
				return "", fmt.Errorf("resolve SQLite database directory: %w", err)
			}
		}
		var err error
		base, err = filepath.Abs(base)
		if err != nil {
			return "", err
		}
		path = filepath.Join(base, path)
	}
	return filepath.Abs(filepath.Clean(path))
}

// resolveSQLiteTarget follows app-owned path links, including links whose file
// or directory target has not been created yet.
func resolveSQLiteTarget(path string) (string, error) {
	absolute, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	for hop := 0; hop < 255; hop++ {
		volume := filepath.VolumeName(absolute)
		rest := strings.TrimPrefix(absolute, volume)
		parts := strings.Split(strings.Trim(rest, string(filepath.Separator)), string(filepath.Separator))
		current := volume + string(filepath.Separator)
		restarted := false
		for i, part := range parts {
			if part == "" || part == "." {
				continue
			}
			next := filepath.Join(current, part)
			info, statErr := os.Lstat(next)
			if errors.Is(statErr, os.ErrNotExist) {
				for _, suffix := range parts[i+1:] {
					next = filepath.Join(next, suffix)
				}
				return filepath.Clean(next), nil
			}
			if statErr != nil {
				return "", statErr
			}
			if info.Mode()&os.ModeSymlink != 0 {
				target, readErr := os.Readlink(next)
				if readErr != nil {
					return "", readErr
				}
				if !filepath.IsAbs(target) {
					target = filepath.Join(filepath.Dir(next), target)
				}
				for _, suffix := range parts[i+1:] {
					target = filepath.Join(target, suffix)
				}
				absolute = filepath.Clean(target)
				restarted = true
				break
			}
			current = next
		}
		if !restarted {
			return filepath.Clean(current), nil
		}
	}
	return "", fmt.Errorf("too many symbolic links resolving %q", path)
}

func configure(db *sql.DB, p Pool) {
	db.SetMaxOpenConns(p.MaxOpen)
	db.SetMaxIdleConns(p.MaxIdle)
	db.SetConnMaxLifetime(p.MaxLifetime)
	db.SetConnMaxIdleTime(p.MaxIdleTime)
}
func ping(ctx context.Context, db *sql.DB) error {
	c, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := db.PingContext(c); err != nil {
		return fmt.Errorf("database ping failed: %w", err)
	}
	return nil
}
func libSQLDSN(raw, token string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return "", fmt.Errorf("invalid libsql URL: %w", err)
	}
	switch strings.ToLower(u.Scheme) {
	case "libsql", "https", "http":
	default:
		return "", fmt.Errorf("unsupported libsql URL scheme %q", u.Scheme)
	}
	q := u.Query()
	if token != "" && q.Get("authToken") == "" {
		q.Set("authToken", token)
	}
	u.RawQuery = q.Encode()
	return u.String(), nil
}

// Read runs fn against the read-only handle with a default simple-read deadline.
func (s *Store) Read(ctx context.Context, fn func(context.Context, *sql.DB) error) error {
	return s.ReadWithTimeout(ctx, ReadTimeout, fn)
}

// ReadWithTimeout runs a read with an explicit bounded timeout.
func (s *Store) ReadWithTimeout(ctx context.Context, timeout time.Duration, fn func(context.Context, *sql.DB) error) error {
	if timeout <= 0 {
		timeout = ReadTimeout
	}
	c, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	if s.mirror != nil {
		return s.mirror.Read(c, fn)
	}
	return fn(c, s.readDB)
}

// Write runs a single short transaction, retrying SQLite busy/locked failures within a 10-second deadline.
func (s *Store) Write(ctx context.Context, fn func(*sql.Tx) error) error {
	return s.WriteWithTimeout(ctx, WriteTimeout, fn)
}

// WriteWithTimeout runs a transaction with a caller-selected timeout.
func (s *Store) WriteWithTimeout(ctx context.Context, timeout time.Duration, fn func(*sql.Tx) error) error {
	if timeout <= 0 {
		timeout = WriteTimeout
	}
	c, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	if s.mirror != nil {
		var err error
		for attempt := 0; attempt < 5; attempt++ {
			err = s.mirror.Write(c, fn)
			if !isBusy(err) {
				return err
			}
			wait := time.Duration(25<<attempt)*time.Millisecond + time.Duration(mathrand.IntN(25))*time.Millisecond
			t := time.NewTimer(wait)
			select {
			case <-t.C:
			case <-c.Done():
				if !t.Stop() {
					<-t.C
				}
				return c.Err()
			}
		}
		return err
	}
	var err error
	for attempt := 0; attempt < 5; attempt++ {
		err = s.writeOnce(c, fn)
		if !isBusy(err) {
			return err
		}
		wait := time.Duration(25<<attempt)*time.Millisecond + time.Duration(mathrand.IntN(25))*time.Millisecond
		t := time.NewTimer(wait)
		select {
		case <-t.C:
		case <-c.Done():
			if !t.Stop() {
				<-t.C
			}
			return c.Err()
		}
	}
	return err
}

// MirrorEngine returns the local remote-database mirror, or nil for SQLite primaries.
func (s *Store) MirrorEngine() *MirrorEngine { return s.mirror }

// MirrorStatus returns the current mirror state, or MirrorOnline for a local primary.
func (s *Store) MirrorStatus() MirrorStatus {
	if s.mirror == nil {
		return MirrorOnline
	}
	return s.mirror.Status()
}
func (s *Store) writeOnce(ctx context.Context, fn func(*sql.Tx) error) error {
	tx, err := s.writeDB.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err = fn(tx); err != nil {
		return err
	}
	return tx.Commit()
}
func isBusy(err error) bool {
	if err == nil {
		return false
	}
	m := strings.ToLower(err.Error())
	return strings.Contains(m, "sqlite_busy") || strings.Contains(m, "sqlite_locked") || strings.Contains(m, "database is locked")
}

// EnsureSchema creates all server state tables and indexes idempotently.
func (s *Store) EnsureSchema(ctx context.Context) error {
	return s.Write(ctx, func(tx *sql.Tx) error {
		statements := schema(s.driver)
		// Phase 1 creates every table before migrations and indexes use its columns.
		for _, stmt := range statements {
			if strings.Contains(stmt, "CREATE TABLE") {
				if _, err := tx.ExecContext(ctx, stmt); err != nil {
					fields := strings.Fields(stmt)
					table := "unknown"
					if len(fields) > 5 {
						table = fields[5]
					}
					return schemaMigrationError(table, stmt)
				}
			}
		}
		// Phase 2 applies canonical renames and adds every column missing from older releases.
		for _, rename := range []struct{ table, old, new string }{{"scheduler_tasks", "task_id", "id"}, {"scheduler_tasks", "task_name", "name"}, {"scheduler_history", "ran_at", "started_at"}} {
			hasOld, e := hasColumn(ctx, tx, TableName(s.driver, rename.table), rename.old)
			if e != nil {
				return schemaMigrationError(TableName(s.driver, rename.table), "PRAGMA table_info")
			}
			hasNew, e := hasColumn(ctx, tx, TableName(s.driver, rename.table), rename.new)
			if e != nil {
				return schemaMigrationError(TableName(s.driver, rename.table), "PRAGMA table_info")
			}
			if hasOld && !hasNew {
				statement := fmt.Sprintf("ALTER TABLE %s RENAME COLUMN %s TO %s", TableName(s.driver, rename.table), rename.old, rename.new)
				if _, e = tx.ExecContext(ctx, statement); e != nil {
					return schemaMigrationError(TableName(s.driver, rename.table), statement)
				}
			}
		}
		for _, column := range []struct{ table, name, definition string }{
			{"scheduler_tasks", "id", "TEXT"}, {"scheduler_tasks", "name", "TEXT NOT NULL DEFAULT ''"}, {"scheduler_tasks", "enabled", "INTEGER NOT NULL DEFAULT 1"}, {"scheduler_tasks", "schedule", "TEXT NOT NULL DEFAULT ''"}, {"scheduler_tasks", "last_run", "INTEGER"}, {"scheduler_tasks", "next_run", "INTEGER"}, {"scheduler_tasks", "last_status", "TEXT"}, {"scheduler_tasks", "last_error", "TEXT"}, {"scheduler_tasks", "run_count", "INTEGER NOT NULL DEFAULT 0"}, {"scheduler_tasks", "fail_count", "INTEGER NOT NULL DEFAULT 0"}, {"scheduler_tasks", "locked_by", "TEXT"}, {"scheduler_tasks", "locked_at", "INTEGER"},
			{"scheduler_history", "task_id", "TEXT NOT NULL DEFAULT ''"}, {"scheduler_history", "started_at", "INTEGER NOT NULL DEFAULT 0"}, {"scheduler_history", "finished_at", "INTEGER"}, {"scheduler_history", "status", "TEXT NOT NULL DEFAULT 'running'"}, {"scheduler_history", "error", "TEXT"}, {"scheduler_history", "duration_ms", "INTEGER"},
			{"security_reports", "id_window", "BIGINT"},
		} {
			table := TableName(s.driver, column.table)
			exists, e := hasColumn(ctx, tx, table, column.name)
			if e != nil {
				return schemaMigrationError(table, "PRAGMA table_info")
			}
			if !exists {
				statement := fmt.Sprintf("ALTER TABLE %s ADD COLUMN %s %s", table, column.name, column.definition)
				if _, e = tx.ExecContext(ctx, statement); e != nil && !isColumnExists(e) {
					return schemaMigrationError(table, statement)
				}
			}
		}
		// Phase 3 migrates stored values only after all columns exist.
		reports := TableName(s.driver, "security_reports")
		hasWindow, err := hasColumn(ctx, tx, reports, "id_window")
		if err != nil {
			return schemaMigrationError(reports, "PRAGMA table_info")
		}
		if hasWindow {
			unixSeconds := "CAST(strftime('%s', created_at) AS INTEGER)"
			floorWindow := "CASE WHEN " + unixSeconds + " < 0 AND " + unixSeconds + " % 172800 != 0 THEN " + unixSeconds + " / 172800 - 1 ELSE " + unixSeconds + " / 172800 END"
			if _, err = tx.ExecContext(ctx, "UPDATE "+reports+" SET id_window = "+floorWindow+" WHERE id_window IS NULL AND strftime('%s', created_at) IS NOT NULL"); err != nil {
				return schemaMigrationError(reports, "UPDATE id_window from created_at")
			}
			var invalid int
			if err = tx.QueryRowContext(ctx, "SELECT COUNT(*) FROM "+reports+" WHERE id_window IS NULL").Scan(&invalid); err != nil {
				return schemaMigrationError(reports, "SELECT COUNT(*) WHERE id_window IS NULL")
			}
			if invalid != 0 {
				return schemaMigrationError(reports, "UPDATE id_window from created_at left unparseable rows")
			}
		}
		if _, err := tx.ExecContext(ctx, "INSERT INTO "+TableName(s.driver, "request_metrics")+"(id,requests_total) VALUES(1,0) ON CONFLICT(id) DO NOTHING"); err != nil {
			return schemaMigrationError(TableName(s.driver, "request_metrics"), "INSERT initial metrics row")
		}
		// Phase 4 creates indexes after the columns they name are present.
		for _, stmt := range statements {
			if strings.Contains(stmt, "CREATE INDEX") || strings.Contains(stmt, "CREATE UNIQUE INDEX") {
				if _, err := tx.ExecContext(ctx, stmt); err != nil {
					fields := strings.Fields(stmt)
					table := "unknown"
					for i, field := range fields {
						if strings.EqualFold(field, "ON") && i+1 < len(fields) {
							table = strings.TrimSuffix(strings.SplitN(fields[i+1], "(", 2)[0], ";")
							break
						}
					}
					return schemaMigrationError(table, stmt)
				}
			}
		}
		return nil
	})
}
func hasColumn(ctx context.Context, tx *sql.Tx, table, column string) (bool, error) {
	rows, err := tx.QueryContext(ctx, "PRAGMA table_info("+table+")")
	if err != nil {
		return false, err
	}
	defer rows.Close()
	for rows.Next() {
		var cid, notnull, pk int
		var name, kind string
		var def any
		if err = rows.Scan(&cid, &name, &kind, &notnull, &def, &pk); err != nil {
			return false, err
		}
		if name == column {
			return true, nil
		}
	}
	return false, rows.Err()
}
func isColumnExists(err error) bool {
	return err != nil && strings.Contains(strings.ToLower(err.Error()), "duplicate column")
}

// InitializeSecrets inserts migrated values first, then creates missing required random secrets.
func (s *Store) InitializeSecrets(ctx context.Context, initial ...Secret) error {
	return s.Write(ctx, func(tx *sql.Tx) error {
		table := TableName(s.driver, "app_secrets")
		now := time.Now().UTC().Format(time.RFC3339Nano)
		for _, secret := range initial {
			if secret.Name == "" || secret.Value == "" {
				return errors.New("invalid initial application secret")
			}
			updated := secret.UpdatedAt
			if updated == "" {
				updated = now
			}
			result, err := tx.ExecContext(ctx, "INSERT INTO "+table+"(name,value,updated_at) VALUES(?,?,?) ON CONFLICT(name) DO NOTHING", secret.Name, secret.Value, updated)
			if err != nil {
				return fmt.Errorf("import application secret: %w", err)
			}
			inserted, err := result.RowsAffected()
			if err != nil {
				return err
			}
			if inserted > 0 {
				details, err := json.Marshal(map[string]string{"key": secret.Name})
				if err != nil {
					return err
				}
				if _, err = tx.ExecContext(ctx, "INSERT INTO "+TableName(s.driver, "audit_log")+"(level,category,action,details,success) VALUES('security','configuration','secret.legacy_imported',?,1)", string(details)); err != nil {
					return fmt.Errorf("audit legacy secret import: %w", err)
				}
			}
		}
		for _, name := range []string{"installation_secret", "cookie_signing_key", "csrf_token_secret"} {
			value := make([]byte, 32)
			if _, err := cryptorand.Read(value); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, "INSERT INTO "+table+"(name,value,updated_at) VALUES(?,?,?) ON CONFLICT(name) DO NOTHING", name, base64.StdEncoding.EncodeToString(value), now); err != nil {
				return fmt.Errorf("initialize application secret: %w", err)
			}
		}
		return nil
	})
}
func schema(driver string) []string {
	t := func(n string) string { return TableName(driver, n) }
	return []string{
		fmt.Sprintf(`CREATE TABLE IF NOT EXISTS %s (key TEXT PRIMARY KEY,count INTEGER NOT NULL DEFAULT 1,prev_count INTEGER NOT NULL DEFAULT 0,window_start INTEGER NOT NULL DEFAULT (strftime('%%s','now')),updated_at INTEGER NOT NULL DEFAULT (strftime('%%s','now')));`, t("rate_limits")),
		fmt.Sprintf(`CREATE INDEX IF NOT EXISTS %s ON %s(window_start);`, t("idx_rate_limits_window"), t("rate_limits")),
		fmt.Sprintf(`CREATE TABLE IF NOT EXISTS %s (id INTEGER PRIMARY KEY AUTOINCREMENT,timestamp INTEGER NOT NULL DEFAULT (strftime('%%s','now')),level TEXT NOT NULL DEFAULT 'info',category TEXT NOT NULL,action TEXT NOT NULL,actor_ip TEXT,target_type TEXT,target_id TEXT,details TEXT,success INTEGER NOT NULL DEFAULT 1);`, t("audit_log")),
		fmt.Sprintf(`CREATE INDEX IF NOT EXISTS %s ON %s(timestamp);`, t("idx_audit_timestamp"), t("audit_log")), fmt.Sprintf(`CREATE INDEX IF NOT EXISTS %s ON %s(category);`, t("idx_audit_category"), t("audit_log")), fmt.Sprintf(`CREATE INDEX IF NOT EXISTS %s ON %s(actor_ip);`, t("idx_audit_actor_ip"), t("audit_log")), fmt.Sprintf(`CREATE INDEX IF NOT EXISTS %s ON %s(target_type,target_id);`, t("idx_audit_target"), t("audit_log")),
		fmt.Sprintf(`CREATE TABLE IF NOT EXISTS %s (name TEXT PRIMARY KEY,value TEXT NOT NULL,updated_at TEXT NOT NULL);`, t("app_secrets")),
		fmt.Sprintf(`CREATE TABLE IF NOT EXISTS %s (tracking_id VARCHAR(32) PRIMARY KEY,id_window BIGINT NOT NULL,severity VARCHAR(16) NOT NULL,component VARCHAR(255) NOT NULL,status VARCHAR(16) NOT NULL DEFAULT 'received',body_enc BLOB NOT NULL,body_alg VARCHAR(16) NOT NULL,contact_enc BLOB,credit_pref VARCHAR(8) NOT NULL DEFAULT 'no',credit_name VARCHAR(100),researcher_comment TEXT NOT NULL DEFAULT '',disclosure_date DATE,cve_requested BOOLEAN NOT NULL DEFAULT FALSE,token_hash VARCHAR(64) NOT NULL,token_last_used DATE,created_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP,updated_at TIMESTAMP NOT NULL DEFAULT CURRENT_TIMESTAMP,closed_at TIMESTAMP);`, t("security_reports")),
		fmt.Sprintf(`CREATE INDEX IF NOT EXISTS %s ON %s(status,created_at);`, t("idx_security_reports_status"), t("security_reports")),
		fmt.Sprintf(`CREATE TABLE IF NOT EXISTS %s (tracking_id VARCHAR(32) PRIMARY KEY,credit VARCHAR(120) NOT NULL,severity VARCHAR(16) NOT NULL,disclosed_on DATE NOT NULL);`, t("security_thanks")),
		fmt.Sprintf(`CREATE TABLE IF NOT EXISTS %s (id INTEGER PRIMARY KEY CHECK(id=1),fingerprint VARCHAR(40) NOT NULL,created_at TIMESTAMP NOT NULL,expires_at TIMESTAMP NOT NULL,last_rotated_at TIMESTAMP,keyservers_published TEXT NOT NULL DEFAULT '[]',revoked BOOLEAN NOT NULL DEFAULT FALSE);`, t("security_pgp_metadata")),
		fmt.Sprintf(`CREATE TABLE IF NOT EXISTS %s (operator_id TEXT NOT NULL,operation TEXT NOT NULL,last_at INTEGER NOT NULL,PRIMARY KEY(operator_id,operation));`, t("security_operation_limits")),
		fmt.Sprintf(`CREATE TABLE IF NOT EXISTS %s (id VARCHAR(32) PRIMARY KEY,answer_hash VARCHAR(64) NOT NULL,expires_at TIMESTAMP NOT NULL);`, t("captcha_challenges")),
		fmt.Sprintf(`CREATE INDEX IF NOT EXISTS %s ON %s(expires_at);`, t("idx_captcha_challenges_expires"), t("captcha_challenges")),
		fmt.Sprintf(`CREATE TABLE IF NOT EXISTS %s (id TEXT PRIMARY KEY,name TEXT NOT NULL,enabled INTEGER NOT NULL DEFAULT 1,schedule TEXT NOT NULL,last_run INTEGER,next_run INTEGER,last_status TEXT,last_error TEXT,run_count INTEGER NOT NULL DEFAULT 0,fail_count INTEGER NOT NULL DEFAULT 0,locked_by TEXT,locked_at INTEGER);`, t("scheduler_tasks")),
		fmt.Sprintf(`CREATE TABLE IF NOT EXISTS %s (id INTEGER PRIMARY KEY CHECK(id=1),requests_total INTEGER NOT NULL DEFAULT 0);`, t("request_metrics")),
		fmt.Sprintf(`CREATE TABLE IF NOT EXISTS %s (hour_start INTEGER PRIMARY KEY,requests_total INTEGER NOT NULL DEFAULT 0);`, t("request_metrics_hourly")),
		fmt.Sprintf(`CREATE TABLE IF NOT EXISTS %s (id INTEGER PRIMARY KEY AUTOINCREMENT,task_id TEXT NOT NULL,started_at INTEGER NOT NULL,finished_at INTEGER,status TEXT NOT NULL,error TEXT,duration_ms INTEGER);`, t("scheduler_history")), fmt.Sprintf(`CREATE INDEX IF NOT EXISTS %s ON %s(task_id);`, t("idx_scheduler_history_task"), t("scheduler_history")), fmt.Sprintf(`CREATE INDEX IF NOT EXISTS %s ON %s(started_at);`, t("idx_scheduler_history_started"), t("scheduler_history")),
		fmt.Sprintf(`CREATE TABLE IF NOT EXISTS %s (id INTEGER PRIMARY KEY AUTOINCREMENT,filename TEXT NOT NULL UNIQUE,filepath TEXT NOT NULL,size_bytes INTEGER NOT NULL,type TEXT NOT NULL DEFAULT 'auto',created_at INTEGER NOT NULL DEFAULT (strftime('%%s','now')),checksum TEXT,notes TEXT);`, t("backups")), fmt.Sprintf(`CREATE INDEX IF NOT EXISTS %s ON %s(created_at);`, t("idx_backups_created"), t("backups")),
		fmt.Sprintf(`CREATE TABLE IF NOT EXISTS %s (ip TEXT PRIMARY KEY,cidr TEXT,block_type TEXT NOT NULL,reason TEXT NOT NULL,blocked_at INTEGER NOT NULL,expires_at INTEGER,offense_count INTEGER NOT NULL DEFAULT 1,auto_blocked INTEGER NOT NULL DEFAULT 1);`, t("ip_blocks")), fmt.Sprintf(`CREATE INDEX IF NOT EXISTS %s ON %s(expires_at);`, t("idx_ip_blocks_expires"), t("ip_blocks")),
		fmt.Sprintf(`CREATE TABLE IF NOT EXISTS %s (id TEXT PRIMARY KEY,created_at INTEGER NOT NULL DEFAULT (strftime('%%s','now')),last_seen_at INTEGER NOT NULL DEFAULT (strftime('%%s','now')));`, t("owners")),
		fmt.Sprintf(`CREATE TABLE IF NOT EXISTS %s (id TEXT PRIMARY KEY,owner_id TEXT NOT NULL REFERENCES %s(id) ON DELETE CASCADE,kind TEXT NOT NULL CHECK(kind IN ('primary','linked')),name TEXT,token_hash TEXT NOT NULL UNIQUE,token_prefix TEXT NOT NULL,token_last4 TEXT NOT NULL,token_enc TEXT NOT NULL,created_at INTEGER NOT NULL DEFAULT (strftime('%%s','now')),rotated_at INTEGER,expires_at INTEGER,last_used_at INTEGER,revoked_at INTEGER,revoked_reason TEXT);`, t("api_tokens"), t("owners")),
		fmt.Sprintf(`CREATE UNIQUE INDEX IF NOT EXISTS %s ON %s(owner_id) WHERE kind='primary' AND revoked_at IS NULL;`, t("idx_api_tokens_primary"), t("api_tokens")), fmt.Sprintf(`CREATE INDEX IF NOT EXISTS %s ON %s(token_hash);`, t("idx_api_tokens_hash"), t("api_tokens")), fmt.Sprintf(`CREATE INDEX IF NOT EXISTS %s ON %s(token_prefix);`, t("idx_api_tokens_prefix"), t("api_tokens")), fmt.Sprintf(`CREATE INDEX IF NOT EXISTS %s ON %s(owner_id);`, t("idx_api_tokens_owner"), t("api_tokens")), fmt.Sprintf(`CREATE INDEX IF NOT EXISTS %s ON %s(revoked_at) WHERE revoked_at IS NULL;`, t("idx_api_tokens_active"), t("api_tokens")),
	}
}

// Backup creates a consistent SQLite snapshot without copying a live database file.
func (s *Store) Backup(ctx context.Context, destination string) error {
	if s.driver != "sqlite" {
		return errors.New("online backup is only available for sqlite")
	}
	if destination == "" {
		return errors.New("backup destination is required")
	}
	if err := os.MkdirAll(filepath.Dir(destination), 0700); err != nil {
		return err
	}
	q := strings.ReplaceAll(destination, "'", "''")
	c, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	_, err := s.writeDB.ExecContext(c, "VACUUM INTO '"+q+"'")
	return err
}

// Close checkpoints WAL before closing the reader and then writer handles.
func (s *Store) Close() error {
	if s.usageStop != nil {
		select {
		case <-s.usageStop:
		default:
			close(s.usageStop)
		}
		<-s.usageDone
	}
	if s.mirrorCancel != nil {
		s.mirrorCancel()
	}
	if s.mirror != nil {
		if err := s.mirror.Close(); err != nil {
			return err
		}
	}
	if s.driver == "sqlite" {
		_, err := s.writeDB.Exec("PRAGMA wal_checkpoint(TRUNCATE)")
		if err != nil {
			return err
		}
	}
	if s.readDB != s.writeDB {
		if err := s.readDB.Close(); err != nil {
			return err
		}
	}
	return s.writeDB.Close()
}

// NewOwnerID returns a cryptographically random owner identifier.
func NewOwnerID() (string, error) {
	b := make([]byte, 16)
	if _, err := cryptorand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}
