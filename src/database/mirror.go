package database

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	MirrorOnline       MirrorStatus = "online"
	MirrorDegraded     MirrorStatus = "degraded"
	MirrorReconnecting MirrorStatus = "reconnecting"
	MirrorMaintenance  MirrorStatus = "maintenance"
	MirrorSyncing      MirrorStatus = "syncing"
)

// MirrorStatus describes which database currently serves requests.
type MirrorStatus string

// MirrorOptions configures a remote libSQL primary and its local SQLite mirror.
type MirrorOptions struct {
	Remote        *sql.DB
	Local         *sql.DB
	LocalPath     string
	Tables        []string
	EncryptionKey []byte
	SyncInterval  time.Duration
	MaxAge        time.Duration
	OnDegraded    func(error)
	OnRecovered   func(int)
	OnConflict    func(MirrorConflict)
	OnStateChange func(MirrorStatus)
}

// MirrorConflict contains only identifying metadata. It never contains row values.
type MirrorConflict struct {
	Table          string
	RowKey         string
	LocalUpdatedAt string
	RemoteUpdatedAt string
}

// MirrorEngine routes database traffic and reconciles a local SQLite replica.
// It does not own the remote handle. It owns Local only when it opened it.
type MirrorEngine struct {
	remote   *sql.DB
	local    *sql.DB
	ownsLocal bool
	key      []byte
	interval time.Duration
	maxAge   time.Duration
	tables   []mirrorTable

	mu           sync.RWMutex
	status       MirrorStatus
	writeGate    bool
	dirty        map[string]bool
	lastAlert    time.Time
	conflicts    int
	closeOnce    sync.Once
	reconcileMu  sync.Mutex
	remoteWriteMu sync.Mutex

	onDegraded    func(error)
	onRecovered   func(int)
	onConflict    func(MirrorConflict)
	onStateChange func(MirrorStatus)
}

type mirrorTable struct {
	name       string
	columns    []string
	primaryKey []string
	hasUpdated bool
}

type mirrorJournalEntry struct {
	seq             int64
	table           string
	rowKey          string
	op              string
	rowData         sql.NullString
	baseUpdatedAt   sql.NullString
	baseRow         sql.NullString
	writtenAt       string
}

type mirrorChange struct {
	seq     int64
	table   string
	rowKey  string
	op      string
	rowData sql.NullString
}

// ErrMirrorMaintenance is returned when no complete mirror can serve a request.
var ErrMirrorMaintenance = errors.New("database unavailable: maintenance mode")

// ErrMirrorSyncing is returned while recovery's full resynchronization gates writes.
var ErrMirrorSyncing = errors.New("database unavailable: mirror synchronization in progress")

// NewMirrorEngine opens or attaches a local SQLite mirror and bootstraps its
// schema, triggers, and first snapshot. A down remote with a complete prior
// snapshot returns a degraded engine; without one it returns maintenance state.
func NewMirrorEngine(ctx context.Context, options MirrorOptions) (*MirrorEngine, error) {
	if options.Remote == nil {
		return nil, errors.New("remote database handle is required")
	}
	if len(options.EncryptionKey) != 32 {
		return nil, errors.New("mirror encryption key must contain 32 bytes")
	}
	if options.Local == nil && options.LocalPath == "" {
		return nil, errors.New("local mirror path is required")
	}
	if options.SyncInterval <= 0 {
		options.SyncInterval = 30 * time.Second
	}
	if options.MaxAge <= 0 {
		options.MaxAge = time.Hour
	}
	engine := &MirrorEngine{
		remote: options.Remote, key: append([]byte(nil), options.EncryptionKey...),
		interval: options.SyncInterval, maxAge: options.MaxAge,
		status: MirrorMaintenance, dirty: make(map[string]bool),
		onDegraded: options.OnDegraded, onRecovered: options.OnRecovered,
		onConflict: options.OnConflict, onStateChange: options.OnStateChange,
	}
	if options.Local != nil {
		engine.local = options.Local
	} else {
		local, err := sql.Open("sqlite", options.LocalPath+"?_pragma=busy_timeout(10000)&_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)&_pragma=foreign_keys(1)")
		if err != nil {
			return nil, fmt.Errorf("open local mirror: %w", err)
		}
		local.SetMaxOpenConns(1)
		local.SetMaxIdleConns(1)
		local.SetConnMaxLifetime(0)
		local.SetConnMaxIdleTime(0)
		engine.local, engine.ownsLocal = local, true
	}
	if err := engine.ensureLocalMetadata(ctx); err != nil {
		_ = engine.closeLocal()
		return nil, err
	}
	if len(options.Tables) > 0 {
		engine.tables = make([]mirrorTable, 0, len(options.Tables))
		for _, name := range options.Tables {
			table, err := engine.inspectTable(ctx, engine.remote, name)
			if err != nil {
				_ = engine.closeLocal()
				return nil, fmt.Errorf("inspect mirror table %s: %w", name, err)
			}
			engine.tables = append(engine.tables, table)
		}
	} else if err := engine.refreshTables(ctx); err != nil {
		engine.tables = defaultMirrorTables()
	}
	engine.tables = orderedMirrorTables(engine.tables)
	if len(engine.tables) == 0 {
		_ = engine.closeLocal()
		return nil, errors.New("no standard database tables are available to mirror")
	}
	if err := engine.ensureRemoteLogAndTriggers(ctx); err != nil {
		if isMirrorConnectionError(err) {
			if engine.hasCompleteSnapshot(ctx) {
				engine.setStatus(MirrorDegraded)
			} else {
				engine.setStatus(MirrorMaintenance)
			}
			return engine, nil
		}
		_ = engine.closeLocal()
		return nil, fmt.Errorf("prepare remote mirror change capture: %w", err)
	}
	if err := engine.ensureLocalTables(ctx); err != nil {
		_ = engine.closeLocal()
		return nil, err
	}
	if err := engine.ensureLocalTriggers(ctx); err != nil {
		_ = engine.closeLocal()
		return nil, err
	}
	if err := engine.reconcile(ctx); err != nil {
		if isMirrorConnectionError(err) {
			if engine.hasCompleteSnapshot(ctx) {
				engine.setStatus(MirrorDegraded)
			} else {
				engine.setStatus(MirrorMaintenance)
			}
			return engine, nil
		}
		_ = engine.closeLocal()
		return nil, fmt.Errorf("initialize database mirror: %w", err)
	}
	return engine, nil
}

// LocalDB returns the SQLite handle used by the mirror.
func (m *MirrorEngine) LocalDB() *sql.DB { return m.local }

// Status returns the current database serving state.
func (m *MirrorEngine) Status() MirrorStatus {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.status
}

// Ready reports whether a completed mirror snapshot is safe to serve.
func (m *MirrorEngine) Ready(ctx context.Context) bool {
	if m.Status() == MirrorMaintenance {
		return m.hasCompleteSnapshot(ctx)
	}
	return true
}

// MarkDegraded switches all reads and writes to the mirror and invokes the
// rate-limited outage callback once per 15-minute interval.
func (m *MirrorEngine) MarkDegraded(cause error) {
	m.mu.Lock()
	old := m.status
	if old == MirrorMaintenance && !m.snapshotCompleteLocked(context.Background()) {
		m.mu.Unlock()
		return
	}
	m.status = MirrorDegraded
	shouldAlert := m.lastAlert.IsZero() || time.Since(m.lastAlert) >= 15*time.Minute
	if shouldAlert {
		m.lastAlert = time.Now()
	}
	callback := m.onDegraded
	stateCallback := m.onStateChange
	m.mu.Unlock()
	_, _ = m.local.ExecContext(context.Background(), "UPDATE mirror_state SET status=? WHERE id=1", string(MirrorDegraded))
	if old != MirrorDegraded && stateCallback != nil {
		stateCallback(MirrorDegraded)
	}
	if shouldAlert && callback != nil {
		callback(cause)
	}
}

// MarkRemoteFailure should be called by the database health probe as soon as a
// remote database_check fails.
func (m *MirrorEngine) MarkRemoteFailure(err error) {
	if err == nil {
		err = errors.New("remote database probe failed")
	}
	m.MarkDegraded(err)
}

// Read uses the mirror while it has a fresh complete snapshot. Stale or dirty
// data is read from the remote; a connectivity failure switches to the mirror
// and retries the request there.
func (m *MirrorEngine) Read(ctx context.Context, fn func(context.Context, *sql.DB) error) error {
	if fn == nil {
		return errors.New("mirror read callback is required")
	}
	state := m.Status()
	if state == MirrorMaintenance {
		if !m.hasCompleteSnapshot(ctx) {
			return ErrMirrorMaintenance
		}
		m.setStatus(MirrorDegraded)
		state = MirrorDegraded
	}
	if state == MirrorDegraded || state == MirrorReconnecting {
		return fn(ctx, m.local)
	}
	if state == MirrorSyncing {
		return fn(ctx, m.local)
	}
	fresh, err := m.freshSnapshot(ctx)
	if err != nil {
		if isMirrorConnectionError(err) {
			m.MarkDegraded(err)
			return fn(ctx, m.local)
		}
		return err
	}
	if fresh {
		if err := fn(ctx, m.local); err == nil {
			return nil
		}
		if remoteErr := fn(ctx, m.remote); remoteErr == nil {
			return nil
		} else if isMirrorConnectionError(remoteErr) {
			m.MarkDegraded(remoteErr)
			return fn(ctx, m.local)
		} else {
			return remoteErr
		}
	}
	if err := fn(ctx, m.remote); err != nil {
		if isMirrorConnectionError(err) {
			m.MarkDegraded(err)
			if !m.hasCompleteSnapshot(ctx) {
				m.setStatus(MirrorMaintenance)
				return ErrMirrorMaintenance
			}
			return fn(ctx, m.local)
		}
		return err
	}
	return nil
}

// Write sends online writes to libSQL. During an outage it executes the same
// transaction callback against SQLite, where capture triggers append the write
// to mirror_journal atomically. Writes fail closed in maintenance/full-sync.
func (m *MirrorEngine) Write(ctx context.Context, fn func(*sql.Tx) error) error {
	if fn == nil {
		return errors.New("mirror write callback is required")
	}
	m.mu.RLock()
	state, gate := m.status, m.writeGate
	m.mu.RUnlock()
	if gate || state == MirrorSyncing {
		return ErrMirrorSyncing
	}
	if state == MirrorMaintenance {
		return ErrMirrorMaintenance
	}
	if state == MirrorDegraded || state == MirrorReconnecting {
		return m.localWrite(ctx, fn)
	}
	if m.Status() != MirrorOnline {
		return m.Write(ctx, fn)
	}
	err := writeMirrorTransaction(ctx, m.remote, fn)
	if err != nil {
		if !isMirrorConnectionError(err) {
			return err
		}
		m.MarkDegraded(err)
		if !m.hasCompleteSnapshot(ctx) {
			m.setStatus(MirrorMaintenance)
			return ErrMirrorMaintenance
		}
		return m.localWrite(ctx, fn)
	}
	if syncErr := m.applyRemoteChanges(ctx); syncErr != nil {
		if isMirrorConnectionError(syncErr) {
			m.MarkDegraded(syncErr)
		} else {
			m.markDirtyAll()
		}
	}
	return nil
}

func (m *MirrorEngine) localWrite(ctx context.Context, fn func(*sql.Tx) error) error {
	if !m.hasCompleteSnapshot(ctx) {
		m.setStatus(MirrorMaintenance)
		return ErrMirrorMaintenance
	}
	return writeMirrorTransaction(ctx, m.local, fn)
}

func writeMirrorTransaction(ctx context.Context, db *sql.DB, fn func(*sql.Tx) error) (err error) {
	ctx, cancel := context.WithTimeout(ctx, TransactionTimeout)
	defer cancel()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if err = fn(tx); err != nil {
		return err
	}
	return tx.Commit()
}

// Start runs bounded periodic reconciliation and outage reporting until ctx ends.
func (m *MirrorEngine) Start(ctx context.Context) {
	go func() {
		ticker := time.NewTicker(m.interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if err := m.reconcile(ctx); err != nil && isMirrorConnectionError(err) {
					m.MarkDegraded(err)
				}
				if m.Status() == MirrorDegraded || m.Status() == MirrorMaintenance {
					m.emitDegradedReminder()
				}
			}
		}
	}()
}

// Reconcile runs one bounded sync cycle. It is safe to call from a scheduler
// database_check task as well as the background sync loop.
func (m *MirrorEngine) Reconcile(ctx context.Context) error { return m.reconcile(ctx) }

func (m *MirrorEngine) reconcile(ctx context.Context) error {
	m.reconcileMu.Lock()
	defer m.reconcileMu.Unlock()
	if err := m.remote.PingContext(ctx); err != nil {
		if isMirrorConnectionError(err) {
			m.MarkDegraded(err)
		}
		return err
	}
	if err := m.refreshTables(ctx); err != nil {
		return err
	}
	if err := m.ensureRemoteLogAndTriggers(ctx); err != nil {
		return err
	}
	if err := m.ensureLocalTables(ctx); err != nil {
		return err
	}
	if err := m.ensureLocalTriggers(ctx); err != nil {
		return err
	}
	state := m.Status()
	if state == MirrorDegraded || state == MirrorMaintenance || state == MirrorReconnecting {
		m.setStatus(MirrorReconnecting)
		if err := m.replayJournal(ctx); err != nil {
			if isMirrorConnectionError(err) {
				m.MarkDegraded(err)
			}
			return err
		}
		m.setWriteGate(true)
		m.setStatus(MirrorSyncing)
		if err := m.fullSync(ctx); err != nil {
			m.setWriteGate(false)
			if isMirrorConnectionError(err) {
				m.MarkDegraded(err)
			}
			return err
		}
		m.setWriteGate(false)
		m.setStatus(MirrorOnline)
		m.mu.Lock()
		conflicts := m.conflicts
		m.conflicts = 0
		callback := m.onRecovered
		m.lastAlert = time.Time{}
		m.mu.Unlock()
		if callback != nil {
			callback(conflicts)
		}
		return nil
	}
	return m.applyRemoteChanges(ctx)
}

func (m *MirrorEngine) replayJournal(ctx context.Context) error {
	for {
		rows, err := m.local.QueryContext(ctx, "SELECT seq,table_name,row_key,op,row_data,base_updated_at,base_row,written_at FROM mirror_journal ORDER BY seq LIMIT 1")
		if err != nil {
			return err
		}
		if !rows.Next() {
			_ = rows.Close()
			return rows.Err()
		}
		var entry mirrorJournalEntry
		if err := rows.Scan(&entry.seq, &entry.table, &entry.rowKey, &entry.op, &entry.rowData, &entry.baseUpdatedAt, &entry.baseRow, &entry.writtenAt); err != nil {
			_ = rows.Close()
			return err
		}
		if err := rows.Close(); err != nil {
			return err
		}
		table, ok := m.tableByName(entry.table)
		if !ok {
			return fmt.Errorf("journal references unknown table %q", entry.table)
		}
		conflict, remoteUpdated, err := m.applyJournalEntry(ctx, table, entry)
		if err != nil {
			return err
		}
		if conflict {
			m.recordConflict(MirrorConflict{Table: entry.table, RowKey: entry.rowKey,
				LocalUpdatedAt: nullString(entry.baseUpdatedAt), RemoteUpdatedAt: remoteUpdated})
		}
		if _, err := m.local.ExecContext(ctx, "DELETE FROM mirror_journal WHERE seq=?", entry.seq); err != nil {
			return err
		}
	}
}

func (m *MirrorEngine) applyJournalEntry(ctx context.Context, table mirrorTable, entry mirrorJournalEntry) (bool, string, error) {
	var base map[string]any
	if entry.baseRow.Valid {
		parsed, err := decodeMirrorJSON(entry.baseRow.String)
		if err != nil {
			return false, "", err
		}
		base = parsed
	}
	var next map[string]any
	if entry.rowData.Valid {
		parsed, err := decodeMirrorJSON(entry.rowData.String)
		if err != nil {
			return false, "", err
		}
		next = parsed
	}
	keySource := base
	if keySource == nil {
		keySource = next
	}
	if keySource == nil {
		return false, "", errors.New("mirror journal entry has no row data")
	}
	keys := make(map[string]any, len(table.primaryKey))
	for _, column := range table.primaryKey {
		value, exists := keySource[column]
		if !exists {
			return false, "", fmt.Errorf("mirror journal row lacks key column %s", column)
		}
		keys[column] = value
	}
	var conflict bool
	var remoteUpdated string
	err := writeMirrorTransaction(ctx, m.remote, func(tx *sql.Tx) error {
		current, err := queryMirrorRow(ctx, tx, table, keys)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if current != nil {
			remoteUpdated = valueString(current["updated_at"])
		}
		if entry.op == "insert" && current != nil && mirrorRowsEqual(current, next) {
			return nil
		}
		if entry.op == "update" && current != nil && mirrorRowsEqual(current, next) {
			return nil
		}
		if entry.op == "delete" && current == nil {
			return nil
		}
		matches := false
		if current == nil {
			matches = base == nil
		} else if table.hasUpdated {
			matches = valueString(current["updated_at"]) == nullString(entry.baseUpdatedAt)
		} else {
			matches = base != nil && mirrorRowsEqual(current, base)
		}
		if !matches {
			conflict = true
			return nil
		}
		if entry.op == "delete" {
			where, args := primaryWhere(table.primaryKey, keys)
			_, err := tx.ExecContext(ctx, "DELETE FROM "+quoteMirrorIdentifier(table.name)+" WHERE "+where, args...)
			return err
		}
		if next == nil {
			return errors.New("mirror journal update has no new row")
		}
		return writeMirrorRow(ctx, tx, table, next)
	})
	return conflict, remoteUpdated, err
}

func (m *MirrorEngine) applyRemoteChanges(ctx context.Context) error {
	m.remoteWriteMu.Lock()
	defer m.remoteWriteMu.Unlock()
	cursor, err := m.localCursor(ctx)
	if err != nil {
		return err
	}
	rows, err := m.remote.QueryContext(ctx, "SELECT seq,table_name,row_key,op,row_data FROM srv_mirror_change_log WHERE seq>? ORDER BY seq", cursor)
	if err != nil {
		return err
	}
	changes := []mirrorChange{}
	for rows.Next() {
		var change mirrorChange
		if err := rows.Scan(&change.seq, &change.table, &change.rowKey, &change.op, &change.rowData); err != nil {
			_ = rows.Close()
			return err
		}
		changes = append(changes, change)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if len(changes) == 0 {
		return nil
	}
	return m.applyChangeBatch(ctx, changes)
}

func (m *MirrorEngine) applyChangeBatch(ctx context.Context, changes []mirrorChange) error {
	tx, err := m.local.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	touched := make(map[string]bool)
	for _, change := range changes {
		table, ok := m.tableByName(change.table)
		if !ok {
			continue
		}
		touched[table.name] = true
		if table.name == "srv_app_secrets" {
			continue
		}
		if err := applyMirrorChange(ctx, tx, table, change); err != nil {
			m.markDirty(table.name)
			return err
		}
	}
	if touched["srv_app_secrets"] {
		if err := m.copySecrets(ctx, tx); err != nil {
			m.markDirty("srv_app_secrets")
			return err
		}
	}
	for name := range touched {
		if err := m.writeCacheMeta(ctx, tx, name, ""); err != nil {
			return err
		}
	}
	last := changes[len(changes)-1].seq
	if _, err := tx.ExecContext(ctx, "UPDATE mirror_engine_state SET value=? WHERE key='remote_cursor'", strconv.FormatInt(last, 10)); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		for name := range touched {
			m.markDirty(name)
		}
		return err
	}
	m.clearDirty(touched)
	return nil
}

func applyMirrorChange(ctx context.Context, tx *sql.Tx, table mirrorTable, change mirrorChange) error {
	var keyValues map[string]any
	if err := json.Unmarshal([]byte(change.rowKey), &keyValues); err != nil {
		return err
	}
	if change.op == "delete" {
		where, args := primaryWhere(table.primaryKey, keyValues)
		_, err := tx.ExecContext(ctx, "DELETE FROM "+quoteMirrorIdentifier(table.name)+" WHERE "+where, args...)
		return err
	}
	if !change.rowData.Valid {
		return nil
	}
	row, err := decodeMirrorJSON(change.rowData.String)
	if err != nil {
		return err
	}
	return writeMirrorRow(ctx, tx, table, row)
}

func (m *MirrorEngine) fullSync(ctx context.Context) error {
	m.remoteWriteMu.Lock()
	defer m.remoteWriteMu.Unlock()
	for _, table := range m.tables {
		if err := m.syncTable(ctx, table); err != nil {
			m.markDirty(table.name)
			return err
		}
	}
	changes, cursor, err := m.remoteChangesAfter(ctx, 0)
	if err != nil {
		return err
	}
	if len(changes) > 0 {
		if err := m.applyChangeBatch(ctx, changes); err != nil {
			return err
		}
	}
	if _, err := m.local.ExecContext(ctx, "UPDATE mirror_engine_state SET value=? WHERE key='remote_cursor'", strconv.FormatInt(cursor, 10)); err != nil {
		return err
	}
	return nil
}

func (m *MirrorEngine) syncTable(ctx context.Context, table mirrorTable) error {
	columns := joinQuoted(table.columns)
	rows, err := m.remote.QueryContext(ctx, "SELECT "+columns+" FROM "+quoteMirrorIdentifier(table.name))
	if err != nil {
		return err
	}
	tx, err := m.local.BeginTx(ctx, nil)
	if err != nil {
		_ = rows.Close()
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, "DELETE FROM "+quoteMirrorIdentifier(table.name)); err != nil {
		_ = rows.Close()
		return err
	}
	columnNames := append([]string(nil), table.columns...)
	for rows.Next() {
		values := make([]any, len(columnNames))
		dest := make([]any, len(values))
		for i := range values {
			dest[i] = &values[i]
		}
		if err := rows.Scan(dest...); err != nil {
			_ = rows.Close()
			return err
		}
		row := make(map[string]any, len(values))
		for i, value := range values {
			row[columnNames[i]] = value
		}
		if table.name == "srv_app_secrets" {
			value, ok := row["value"].(string)
			if !ok {
				_ = rows.Close()
				return errors.New("app_secrets value is not text")
			}
			encrypted, err := encryptMirrorSecret(m.key, value)
			if err != nil {
				_ = rows.Close()
				return err
			}
			row["value"] = encrypted
		}
		if err := writeMirrorRow(ctx, tx, table, row); err != nil {
			_ = rows.Close()
			return err
		}
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if err := m.writeCacheMeta(ctx, tx, table.name, ""); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	m.clearDirty(map[string]bool{table.name: true})
	return nil
}

func (m *MirrorEngine) copySecrets(ctx context.Context, tx *sql.Tx) error {
	table, ok := m.tableByName("srv_app_secrets")
	if !ok {
		return nil
	}
	rows, err := m.remote.QueryContext(ctx, "SELECT "+joinQuoted(table.columns)+" FROM "+quoteMirrorIdentifier(table.name))
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	if _, err := tx.ExecContext(ctx, "DELETE FROM "+quoteMirrorIdentifier(table.name)); err != nil {
		return err
	}
	for rows.Next() {
		values := make([]any, len(table.columns))
		dest := make([]any, len(values))
		for i := range values {
			dest[i] = &values[i]
		}
		if err := rows.Scan(dest...); err != nil {
			return err
		}
		row := make(map[string]any, len(values))
		for i, value := range values {
			row[table.columns[i]] = value
		}
		value, ok := row["value"].(string)
		if !ok {
			return errors.New("app_secrets value is not text")
		}
		row["value"], err = encryptMirrorSecret(m.key, value)
		if err != nil {
			return err
		}
		if err := writeMirrorRow(ctx, tx, table, row); err != nil {
			return err
		}
	}
	return rows.Err()
}

// DecryptSecretValue returns a plaintext app_secrets value read from the mirror.
// Callers must use this only for secret-aware APIs; generic table rows stay opaque.
func (m *MirrorEngine) DecryptSecretValue(ciphertext string) (string, error) {
	return decryptMirrorSecret(m.key, ciphertext)
}

// EncryptSecretValue stores one secret in the mirror's enc:v1 representation.
func (m *MirrorEngine) EncryptSecretValue(plaintext string) (string, error) {
	return encryptMirrorSecret(m.key, plaintext)
}

// JournalCount returns the number of pending degraded writes without exposing data.
func (m *MirrorEngine) JournalCount(ctx context.Context) (int64, error) {
	var count int64
	err := m.local.QueryRowContext(ctx, "SELECT COUNT(*) FROM mirror_journal").Scan(&count)
	return count, err
}

// Close stops use of the local database and closes it only when this engine opened it.
func (m *MirrorEngine) Close() error {
	var err error
	m.closeOnce.Do(func() { err = m.closeLocal() })
	return err
}

func (m *MirrorEngine) closeLocal() error {
	if m.ownsLocal && m.local != nil {
		return m.local.Close()
	}
	return nil
}

func (m *MirrorEngine) ensureLocalMetadata(ctx context.Context) error {
	statements := []string{
		`CREATE TABLE IF NOT EXISTS cache_meta (table_name TEXT PRIMARY KEY,synced_at TEXT NOT NULL,watermark TEXT NOT NULL DEFAULT '')`,
		`CREATE TABLE IF NOT EXISTS mirror_journal (seq INTEGER PRIMARY KEY AUTOINCREMENT,table_name TEXT NOT NULL,row_key TEXT NOT NULL,op TEXT NOT NULL CHECK(op IN ('insert','update','delete')),row_data TEXT,base_updated_at TEXT,base_row TEXT,written_at TEXT NOT NULL)`,
		`CREATE TABLE IF NOT EXISTS mirror_engine_state (key TEXT PRIMARY KEY,value TEXT NOT NULL)`,
		`CREATE TABLE IF NOT EXISTS mirror_dirty (table_name TEXT PRIMARY KEY,marked_at TEXT NOT NULL)`,
		`CREATE TABLE IF NOT EXISTS mirror_state (id INTEGER PRIMARY KEY CHECK(id=1),status TEXT NOT NULL,write_gate INTEGER NOT NULL DEFAULT 0)`,
		`INSERT INTO mirror_engine_state(key,value) VALUES('remote_cursor','0') ON CONFLICT(key) DO NOTHING`,
		`INSERT INTO mirror_state(id,status,write_gate) VALUES(1,'maintenance',0) ON CONFLICT(id) DO NOTHING`,
	}
	for _, statement := range statements {
		if _, err := m.local.ExecContext(ctx, statement); err != nil {
			return fmt.Errorf("create mirror metadata: %w", err)
		}
	}
	return nil
}

func (m *MirrorEngine) ensureLocalTables(ctx context.Context) error {
	for _, table := range m.tables {
		var ddl sql.NullString
		if err := m.remote.QueryRowContext(ctx, "SELECT sql FROM sqlite_master WHERE type='table' AND name=?", table.name).Scan(&ddl); err != nil {
			return err
		}
		if !ddl.Valid || ddl.String == "" {
			return fmt.Errorf("remote schema missing table %s", table.name)
		}
		localDDL := strings.Replace(ddl.String, "CREATE TABLE ", "CREATE TABLE IF NOT EXISTS ", 1)
		if _, err := m.local.ExecContext(ctx, localDDL); err != nil {
			return fmt.Errorf("create mirror table %s: %w", table.name, err)
		}
	}
	rows, err := m.remote.QueryContext(ctx, "SELECT sql FROM sqlite_master WHERE type='index' AND sql IS NOT NULL")
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	for rows.Next() {
		var ddl string
		if err := rows.Scan(&ddl); err != nil {
			return err
		}
		if !strings.Contains(ddl, "srv_") || strings.Contains(strings.ToLower(ddl), "mirror_change_log") {
			continue
		}
		if _, err := m.local.ExecContext(ctx, ddl); err != nil && !strings.Contains(strings.ToLower(err.Error()), "already exists") {
			return fmt.Errorf("create mirror index: %w", err)
		}
	}
	return rows.Err()
}

func (m *MirrorEngine) ensureRemoteLogAndTriggers(ctx context.Context) error {
	if _, err := m.remote.ExecContext(ctx, `CREATE TABLE IF NOT EXISTS srv_mirror_change_log (seq INTEGER PRIMARY KEY AUTOINCREMENT,table_name TEXT NOT NULL,row_key TEXT NOT NULL,op TEXT NOT NULL,row_data TEXT,base_updated_at TEXT,base_row TEXT,written_at TEXT NOT NULL)`); err != nil {
		return err
	}
	for _, table := range m.tables {
		if err := m.installRemoteTriggers(ctx, table); err != nil {
			return err
		}
	}
	return nil
}

func (m *MirrorEngine) ensureLocalTriggers(ctx context.Context) error {
	for _, table := range m.tables {
		if err := m.installLocalTriggers(ctx, table); err != nil {
			return err
		}
	}
	return nil
}

func (m *MirrorEngine) installRemoteTriggers(ctx context.Context, table mirrorTable) error {
	for _, event := range []string{"insert", "update", "delete"} {
		name := triggerName("remote", table.name, event)
		if _, err := m.remote.ExecContext(ctx, "DROP TRIGGER IF EXISTS "+quoteMirrorIdentifier(name)); err != nil {
			return err
		}
		rowAlias, baseAlias, op := "NEW", "NULL", "insert"
		switch event {
		case "update":
			rowAlias, baseAlias, op = "NEW", "OLD", "update"
		case "delete":
			rowAlias, baseAlias, op = "OLD", "OLD", "delete"
		}
		keyJSON, err := jsonObjectExpression(table.primaryKey, rowAlias)
		if err != nil {
			return err
		}
		rowJSON := "NULL"
		if event != "delete" && table.name != "srv_app_secrets" {
			rowJSON, err = jsonObjectExpression(table.columns, rowAlias)
			if err != nil {
				return err
			}
		}
		baseJSON := "NULL"
		if event != "insert" && table.name != "srv_app_secrets" {
			baseJSON, err = jsonObjectExpression(table.columns, baseAlias)
			if err != nil {
				return err
			}
		}
		updated := "NULL"
		if table.hasUpdated && event != "insert" {
			updated = "CAST(OLD.updated_at AS TEXT)"
		}
		statement := fmt.Sprintf(`CREATE TRIGGER %s AFTER %s ON %s BEGIN INSERT INTO srv_mirror_change_log(table_name,row_key,op,row_data,base_updated_at,base_row,written_at) VALUES(%s,%s,%s,%s,%s,%s,strftime('%%Y-%%m-%%dT%%H:%%M:%%fZ','now')); END`, quoteMirrorIdentifier(name), strings.ToUpper(event), quoteMirrorIdentifier(table.name), quoteMirrorString(table.name), keyJSON, quoteMirrorString(op), rowJSON, updated, baseJSON)
		if _, err := m.remote.ExecContext(ctx, statement); err != nil {
			return fmt.Errorf("install remote %s trigger for %s: %w", event, table.name, err)
		}
	}
	return nil
}

func (m *MirrorEngine) installLocalTriggers(ctx context.Context, table mirrorTable) error {
	for _, event := range []string{"insert", "update", "delete"} {
		name := triggerName("local", table.name, event)
		if _, err := m.local.ExecContext(ctx, "DROP TRIGGER IF EXISTS "+quoteMirrorIdentifier(name)); err != nil {
			return err
		}
		if table.name == "srv_app_secrets" {
			statement := fmt.Sprintf(`CREATE TRIGGER %s BEFORE %s ON %s WHEN (SELECT status FROM mirror_state WHERE id=1) IN ('degraded','reconnecting','maintenance') BEGIN SELECT RAISE(ABORT,'secret writes are unavailable while database is degraded'); END`, quoteMirrorIdentifier(name), strings.ToUpper(event), quoteMirrorIdentifier(table.name))
			if _, err := m.local.ExecContext(ctx, statement); err != nil {
				return err
			}
			continue
		}
		rowAlias, baseAlias, op := "NEW", "NULL", "insert"
		switch event {
		case "update":
			rowAlias, baseAlias, op = "NEW", "OLD", "update"
		case "delete":
			rowAlias, baseAlias, op = "OLD", "OLD", "delete"
		}
		keyJSON, err := jsonObjectExpression(table.primaryKey, rowAlias)
		if err != nil {
			return err
		}
		rowJSON := "NULL"
		if event != "delete" {
			rowJSON, err = jsonObjectExpression(table.columns, rowAlias)
			if err != nil {
				return err
			}
		}
		baseJSON := "NULL"
		if event != "insert" {
			baseJSON, err = jsonObjectExpression(table.columns, baseAlias)
			if err != nil {
				return err
			}
		}
		updated := "NULL"
		if table.hasUpdated && event != "insert" {
			updated = "CAST(OLD.updated_at AS TEXT)"
		}
		statement := fmt.Sprintf(`CREATE TRIGGER %s AFTER %s ON %s WHEN (SELECT status FROM mirror_state WHERE id=1) IN ('degraded','reconnecting') AND (SELECT write_gate FROM mirror_state WHERE id=1)=0 BEGIN INSERT INTO mirror_journal(table_name,row_key,op,row_data,base_updated_at,base_row,written_at) VALUES(%s,%s,%s,%s,%s,%s,strftime('%%Y-%%m-%%dT%%H:%%M:%%fZ','now')); END`, quoteMirrorIdentifier(name), strings.ToUpper(event), quoteMirrorIdentifier(table.name), quoteMirrorString(table.name), keyJSON, quoteMirrorString(op), rowJSON, updated, baseJSON)
		if _, err := m.local.ExecContext(ctx, statement); err != nil {
			return fmt.Errorf("install local %s trigger for %s: %w", event, table.name, err)
		}
	}
	return nil
}

func (m *MirrorEngine) refreshTables(ctx context.Context) error {
	rows, err := m.remote.QueryContext(ctx, "SELECT name FROM sqlite_master WHERE type='table' AND name LIKE 'srv_%' ORDER BY name")
	if err != nil {
		return err
	}
	defer func() { _ = rows.Close() }()
	var names []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			return err
		}
		if name == "srv_rate_limits" || name == "srv_mirror_change_log" || strings.HasPrefix(name, "srv_sqlite_") {
			continue
		}
		names = append(names, name)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if len(names) == 0 {
		return errors.New("remote database contains no standard srv_ tables")
	}
	tables := make([]mirrorTable, 0, len(names))
	for _, name := range names {
		table, err := m.inspectTable(ctx, m.remote, name)
		if err != nil {
			return err
		}
		tables = append(tables, table)
	}
	m.tables = orderedMirrorTables(tables)
	return nil
}

func (m *MirrorEngine) inspectTable(ctx context.Context, db *sql.DB, name string) (mirrorTable, error) {
	if !validMirrorIdentifier(name) || !strings.HasPrefix(name, "srv_") || name == "srv_rate_limits" {
		return mirrorTable{}, fmt.Errorf("invalid or excluded table %q", name)
	}
	rows, err := db.QueryContext(ctx, "PRAGMA table_info("+quoteMirrorIdentifier(name)+")")
	if err != nil {
		return mirrorTable{}, err
	}
	defer func() { _ = rows.Close() }()
	table := mirrorTable{name: name}
	type primaryColumn struct {
		order int
		name  string
	}
	var primary []primaryColumn
	for rows.Next() {
		var cid, notNull, primaryOrder int
		var column, kind string
		var defaultValue any
		if err := rows.Scan(&cid, &column, &kind, &notNull, &defaultValue, &primaryOrder); err != nil {
			return mirrorTable{}, err
		}
		table.columns = append(table.columns, column)
		if column == "updated_at" {
			table.hasUpdated = true
		}
		if primaryOrder > 0 {
			primary = append(primary, primaryColumn{order: primaryOrder, name: column})
		}
	}
	if err := rows.Err(); err != nil {
		return mirrorTable{}, err
	}
	sort.Slice(primary, func(i, j int) bool { return primary[i].order < primary[j].order })
	for _, column := range primary {
		table.primaryKey = append(table.primaryKey, column.name)
	}
	if len(table.columns) == 0 || len(table.primaryKey) == 0 {
		return mirrorTable{}, fmt.Errorf("table %s must have columns and a primary key", name)
	}
	return table, nil
}

func (m *MirrorEngine) hasCompleteSnapshot(ctx context.Context) bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.snapshotCompleteLocked(ctx)
}

func (m *MirrorEngine) snapshotCompleteLocked(ctx context.Context) bool {
	if len(m.tables) == 0 {
		return false
	}
	for _, table := range m.tables {
		var count int
		if err := m.local.QueryRowContext(ctx, "SELECT COUNT(*) FROM cache_meta WHERE table_name=?", table.name).Scan(&count); err != nil || count == 0 {
			return false
		}
		var exists int
		if err := m.local.QueryRowContext(ctx, "SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name=?", table.name).Scan(&exists); err != nil || exists == 0 {
			return false
		}
	}
	return true
}

func (m *MirrorEngine) freshSnapshot(ctx context.Context) (bool, error) {
	if !m.hasCompleteSnapshot(ctx) {
		return false, nil
	}
	m.mu.RLock()
	dirty := len(m.dirty) > 0
	m.mu.RUnlock()
	if dirty {
		return false, nil
	}
	cutoff := time.Now().UTC().Add(-m.maxAge)
	for _, table := range m.tables {
		var synced string
		if err := m.local.QueryRowContext(ctx, "SELECT synced_at FROM cache_meta WHERE table_name=?", table.name).Scan(&synced); err != nil {
			return false, err
		}
		timeValue, err := time.Parse(time.RFC3339Nano, synced)
		if err != nil || timeValue.Before(cutoff) {
			return false, nil
		}
	}
	return true, nil
}

func (m *MirrorEngine) writeCacheMeta(ctx context.Context, tx *sql.Tx, table, watermark string) error {
	if watermark == "" {
		var value sql.NullString
		err := tx.QueryRowContext(ctx, "SELECT CAST(MAX(updated_at) AS TEXT) FROM "+quoteMirrorIdentifier(table)).Scan(&value)
		if err == nil && value.Valid {
			watermark = value.String
		}
	}
	_, err := tx.ExecContext(ctx, "INSERT INTO cache_meta(table_name,synced_at,watermark) VALUES(?,?,?) ON CONFLICT(table_name) DO UPDATE SET synced_at=excluded.synced_at,watermark=excluded.watermark", table, time.Now().UTC().Format(time.RFC3339Nano), watermark)
	return err
}

func (m *MirrorEngine) localCursor(ctx context.Context) (int64, error) {
	var cursor string
	if err := m.local.QueryRowContext(ctx, "SELECT value FROM mirror_engine_state WHERE key='remote_cursor'").Scan(&cursor); err != nil {
		return 0, err
	}
	return strconv.ParseInt(cursor, 10, 64)
}

func (m *MirrorEngine) remoteChangesAfter(ctx context.Context, after int64) ([]mirrorChange, int64, error) {
	rows, err := m.remote.QueryContext(ctx, "SELECT seq,table_name,row_key,op,row_data FROM srv_mirror_change_log WHERE seq>? ORDER BY seq", after)
	if err != nil {
		return nil, after, err
	}
	defer func() { _ = rows.Close() }()
	changes := []mirrorChange{}
	last := after
	for rows.Next() {
		var change mirrorChange
		if err := rows.Scan(&change.seq, &change.table, &change.rowKey, &change.op, &change.rowData); err != nil {
			return nil, after, err
		}
		last = change.seq
		changes = append(changes, change)
	}
	return changes, last, rows.Err()
}

func (m *MirrorEngine) tableByName(name string) (mirrorTable, bool) {
	for _, table := range m.tables {
		if table.name == name {
			return table, true
		}
	}
	return mirrorTable{}, false
}

func (m *MirrorEngine) setStatus(status MirrorStatus) {
	m.mu.Lock()
	old := m.status
	m.status = status
	m.mu.Unlock()
	_, _ = m.local.Exec("UPDATE mirror_state SET status=? WHERE id=1", string(status))
	if old != status && m.onStateChange != nil {
		m.onStateChange(status)
	}
}

func (m *MirrorEngine) setWriteGate(enabled bool) {
	m.mu.Lock()
	m.writeGate = enabled
	m.mu.Unlock()
	value := 0
	if enabled {
		value = 1
	}
	_, _ = m.local.Exec("UPDATE mirror_state SET write_gate=? WHERE id=1", value)
}

func (m *MirrorEngine) markDirty(table string) {
	m.mu.Lock()
	m.dirty[table] = true
	m.mu.Unlock()
	_, _ = m.local.Exec("INSERT INTO mirror_dirty(table_name,marked_at) VALUES(?,?) ON CONFLICT(table_name) DO UPDATE SET marked_at=excluded.marked_at", table, time.Now().UTC().Format(time.RFC3339Nano))
}

func (m *MirrorEngine) markDirtyAll() {
	for _, table := range m.tables {
		m.markDirty(table.name)
	}
}

func (m *MirrorEngine) clearDirty(tables map[string]bool) {
	m.mu.Lock()
	for table := range tables {
		delete(m.dirty, table)
		_, _ = m.local.Exec("DELETE FROM mirror_dirty WHERE table_name=?", table)
	}
	m.mu.Unlock()
}

func (m *MirrorEngine) recordConflict(conflict MirrorConflict) {
	m.mu.Lock()
	m.conflicts++
	callback := m.onConflict
	m.mu.Unlock()
	if callback != nil {
		callback(conflict)
	}
}

func (m *MirrorEngine) emitDegradedReminder() {
	m.mu.Lock()
	if !m.lastAlert.IsZero() && time.Since(m.lastAlert) < 15*time.Minute {
		m.mu.Unlock()
		return
	}
	m.lastAlert = time.Now()
	callback := m.onDegraded
	m.mu.Unlock()
	if callback != nil {
		callback(errors.New("remote database remains unreachable"))
	}
}

func orderedMirrorTables(tables []mirrorTable) []mirrorTable {
	ordered := append([]mirrorTable(nil), tables...)
	priority := map[string]int{
		"srv_owners": 0,
		"srv_api_tokens": 1,
	}
	sort.SliceStable(ordered, func(i, j int) bool {
		pi, existsI := priority[ordered[i].name]
		pj, existsJ := priority[ordered[j].name]
		if !existsI {
			pi = 100
		}
		if !existsJ {
			pj = 100
		}
		if pi != pj {
			return pi < pj
		}
		return ordered[i].name < ordered[j].name
	})
	return ordered
}

func defaultMirrorTables() []mirrorTable {
	names := []string{"srv_audit_log", "srv_app_secrets", "srv_security_reports", "srv_security_thanks", "srv_security_pgp_metadata", "srv_security_operation_limits", "srv_captcha_challenges", "srv_scheduler_tasks", "srv_request_metrics", "srv_request_metrics_hourly", "srv_scheduler_history", "srv_backups", "srv_ip_blocks", "srv_owners", "srv_api_tokens"}
	tables := make([]mirrorTable, 0, len(names))
	for _, name := range names {
		tables = append(tables, mirrorTable{name: name})
	}
	return tables
}

func jsonObjectExpression(columns []string, alias string) (string, error) {
	if len(columns) == 0 {
		return "NULL", errors.New("cannot encode an empty row")
	}
	parts := make([]string, 0, len(columns)*2)
	for _, column := range columns {
		if !validMirrorIdentifier(column) {
			return "", fmt.Errorf("invalid mirror column %q", column)
		}
		parts = append(parts, quoteMirrorString(column))
		value := alias + "." + quoteMirrorIdentifier(column)
		jsonValue := "json_quote(" + value + ")"
		blob := "json_object('__mirror_blob_hex__',hex(" + value + "))"
		parts = append(parts, "json(CASE WHEN typeof("+value+")='blob' THEN "+blob+" ELSE "+jsonValue+" END)")
	}
	return "json_object(" + strings.Join(parts, ",") + ")", nil
}

func decodeMirrorJSON(raw string) (map[string]any, error) {
	decoder := json.NewDecoder(strings.NewReader(raw))
	decoder.UseNumber()
	var value map[string]any
	if err := decoder.Decode(&value); err != nil {
		return nil, err
	}
	for key, item := range value {
		converted, err := decodeMirrorValue(item)
		if err != nil {
			return nil, err
		}
		value[key] = converted
	}
	return value, nil
}

func decodeMirrorValue(value any) (any, error) {
	switch typed := value.(type) {
	case json.Number:
		if integer, err := typed.Int64(); err == nil {
			return integer, nil
		}
		return typed.Float64()
	case map[string]any:
		if len(typed) == 1 {
			if encoded, ok := typed["__mirror_blob_hex__"].(string); ok {
				return hex.DecodeString(encoded)
			}
		}
		for key, child := range typed {
			converted, err := decodeMirrorValue(child)
			if err != nil {
				return nil, err
			}
			typed[key] = converted
		}
		return typed, nil
	case []any:
		for index, child := range typed {
			converted, err := decodeMirrorValue(child)
			if err != nil {
				return nil, err
			}
			typed[index] = converted
		}
		return typed, nil
	default:
		return value, nil
	}
}

func writeMirrorRow(ctx context.Context, tx *sql.Tx, table mirrorTable, row map[string]any) error {
	columns := make([]string, 0, len(table.columns))
	args := make([]any, 0, len(table.columns))
	for _, column := range table.columns {
		value, exists := row[column]
		if !exists {
			continue
		}
		columns = append(columns, column)
		args = append(args, value)
	}
	if len(columns) == 0 {
		return fmt.Errorf("row for %s has no known columns", table.name)
	}
	quotedColumns := joinQuoted(columns)
	placeholders := strings.TrimRight(strings.Repeat("?,", len(columns)), ",")
	updates := []string{}
	pk := make(map[string]bool, len(table.primaryKey))
	for _, key := range table.primaryKey {
		pk[key] = true
	}
	for _, column := range columns {
		if !pk[column] {
			updates = append(updates, quoteMirrorIdentifier(column)+"=excluded."+quoteMirrorIdentifier(column))
		}
	}
	query := "INSERT INTO " + quoteMirrorIdentifier(table.name) + "(" + quotedColumns + ") VALUES(" + placeholders + ")"
	if len(updates) > 0 {
		query += " ON CONFLICT(" + joinQuoted(table.primaryKey) + ") DO UPDATE SET " + strings.Join(updates, ",")
	} else {
		query += " ON CONFLICT(" + joinQuoted(table.primaryKey) + ") DO NOTHING"
	}
	_, err := tx.ExecContext(ctx, query, args...)
	return err
}

func queryMirrorRow(ctx context.Context, tx *sql.Tx, table mirrorTable, keys map[string]any) (map[string]any, error) {
	where, args := primaryWhere(table.primaryKey, keys)
	values := make([]any, len(table.columns))
	dest := make([]any, len(values))
	for i := range values {
		dest[i] = &values[i]
	}
	if err := tx.QueryRowContext(ctx, "SELECT "+joinQuoted(table.columns)+" FROM "+quoteMirrorIdentifier(table.name)+" WHERE "+where, args...).Scan(dest...); err != nil {
		return nil, err
	}
	row := make(map[string]any, len(values))
	for i, value := range values {
		row[table.columns[i]] = value
	}
	return row, nil
}

func primaryWhere(keys []string, values map[string]any) (string, []any) {
	parts := make([]string, 0, len(keys))
	args := make([]any, 0, len(keys))
	for _, key := range keys {
		parts = append(parts, quoteMirrorIdentifier(key)+"=?")
		args = append(args, values[key])
	}
	return strings.Join(parts, " AND "), args
}

func mirrorRowsEqual(left, right map[string]any) bool {
	if len(left) != len(right) {
		return false
	}
	for key, leftValue := range left {
		rightValue, exists := right[key]
		if !exists || !mirrorValuesEqual(leftValue, rightValue) {
			return false
		}
	}
	return true
}

func mirrorValuesEqual(left, right any) bool {
	switch l := left.(type) {
	case []byte:
		r, ok := right.([]byte)
		return ok && string(l) == string(r)
	case int64:
		switch r := right.(type) {
		case int:
			return l == int64(r)
		case int64:
			return l == r
		case float64:
			return float64(l) == r
		}
	case int:
		return mirrorValuesEqual(int64(l), right)
	}
	return fmt.Sprint(left) == fmt.Sprint(right)
}

func encryptMirrorSecret(key []byte, plaintext string) (string, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return "", err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	nonce := make([]byte, aead.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return "", err
	}
	sealed := aead.Seal(nonce, nonce, []byte(plaintext), nil)
	return "enc:v1:" + base64.StdEncoding.EncodeToString(sealed), nil
}

func decryptMirrorSecret(key []byte, ciphertext string) (string, error) {
	if !strings.HasPrefix(ciphertext, "enc:v1:") {
		return "", errors.New("mirror secret is not encrypted")
	}
	data, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(ciphertext, "enc:v1:"))
	if err != nil {
		return "", err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return "", err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return "", err
	}
	if len(data) < aead.NonceSize() {
		return "", errors.New("mirror secret ciphertext is too short")
	}
	nonce, encrypted := data[:aead.NonceSize()], data[aead.NonceSize():]
	plaintext, err := aead.Open(nil, nonce, encrypted, nil)
	if err != nil {
		return "", err
	}
	return string(plaintext), nil
}

func triggerName(scope, table, event string) string {
	return "mirror_" + scope + "_" + strings.TrimPrefix(table, "srv_") + "_" + event
}

func joinQuoted(values []string) string {
	quoted := make([]string, len(values))
	for i, value := range values {
		quoted[i] = quoteMirrorIdentifier(value)
	}
	return strings.Join(quoted, ",")
}

func quoteMirrorIdentifier(value string) string { return `"` + strings.ReplaceAll(value, `"`, `""`) + `"` }
func quoteMirrorString(value string) string     { return "'" + strings.ReplaceAll(value, "'", "''") + "'" }

func validMirrorIdentifier(value string) bool {
	if value == "" {
		return false
	}
	for index, char := range value {
		if char != '_' && (char < 'a' || char > 'z') && (char < 'A' || char > 'Z') && (index == 0 || char < '0' || char > '9') {
			return false
		}
	}
	return true
}

func isMirrorConnectionError(err error) bool {
	if err == nil {
		return false
	}
	var networkError net.Error
	if errors.As(err, &networkError) || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
		return true
	}
	message := strings.ToLower(err.Error())
	for _, fragment := range []string{"connection refused", "connection reset", "connection closed", "broken pipe", "unexpected eof", "i/o timeout", "no such host", "network is unreachable", "host is unreachable", "context deadline exceeded", "server is busy", "temporarily unavailable"} {
		if strings.Contains(message, fragment) {
			return true
		}
	}
	return false
}

func nullString(value sql.NullString) string {
	if value.Valid {
		return value.String
	}
	return ""
}

func valueString(value any) string {
	if value == nil {
		return ""
	}
	return fmt.Sprint(value)
}
