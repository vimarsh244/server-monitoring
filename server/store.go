package main

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	_ "modernc.org/sqlite"
)

var (
	ErrNotFound  = errors.New("not found")
	ErrNameTaken = errors.New("a machine with that name already exists")
)

const schemaVersion = 4

// Retention is stored as a number of days. Zero means forever (never prune);
// finite values range from 1 to maxRetentionDays. A NULL device override
// inherits the global setting.
const (
	retentionForever = 0
	maxRetentionDays = 365
)

const schemaSQL = `
CREATE TABLE IF NOT EXISTS settings (
	key   TEXT PRIMARY KEY,
	value INTEGER NOT NULL
);
INSERT OR IGNORE INTO settings(key, value) VALUES
	('interval_seconds', 30),
	('offline_after_misses', 3),
	('retention_days', 30),
	('config_version', 1);

CREATE TABLE IF NOT EXISTS devices (
	id                TEXT PRIMARY KEY,
	name              TEXT NOT NULL COLLATE NOCASE UNIQUE,
	token_hash        TEXT NOT NULL UNIQUE,
	enroll_key_hash   TEXT,
	created_at        INTEGER NOT NULL,
	last_seen         INTEGER,
	last_ip           TEXT NOT NULL DEFAULT '',
	hostname          TEXT NOT NULL DEFAULT '',
	os                TEXT NOT NULL DEFAULT '',
	kernel            TEXT NOT NULL DEFAULT '',
	arch              TEXT NOT NULL DEFAULT '',
	agent_version     TEXT NOT NULL DEFAULT '',
	interval_override INTEGER,
	retention_override INTEGER
);
-- Each machine gets its own random enrollment key. Only its SHA-256 hash is
-- stored, and it can enroll only the device row it belongs to.
CREATE UNIQUE INDEX IF NOT EXISTS idx_devices_enroll_key_hash ON devices(enroll_key_hash) WHERE enroll_key_hash IS NOT NULL;

CREATE TABLE IF NOT EXISTS reports (
	id         INTEGER PRIMARY KEY AUTOINCREMENT,
	device_id  TEXT NOT NULL REFERENCES devices(id) ON DELETE CASCADE,
	ts         INTEGER NOT NULL,
	cpu        REAL NOT NULL,
	mem        REAL NOT NULL,
	disk       REAL NOT NULL,
	mem_used   INTEGER NOT NULL DEFAULT 0,
	mem_total  INTEGER NOT NULL DEFAULT 0,
	disk_used  INTEGER NOT NULL DEFAULT 0,
	disk_total INTEGER NOT NULL DEFAULT 0,
	load1      REAL NOT NULL DEFAULT 0,
	uptime     INTEGER NOT NULL DEFAULT 0,
	cores      INTEGER NOT NULL DEFAULT 0
);
-- Covering index: series and sparkline queries read cpu/mem/disk/load1
-- straight from the index instead of looking up each report row.
CREATE INDEX IF NOT EXISTS idx_reports_device_ts_metrics ON reports(device_id, ts, id, cpu, mem, disk, load1);
CREATE INDEX IF NOT EXISTS idx_reports_ts ON reports(ts);

-- Only the newest process list is useful, so it lives outside the history
-- table. This keeps each historical report tiny (~100 bytes).
CREATE TABLE IF NOT EXISTS device_processes (
	device_id TEXT PRIMARY KEY REFERENCES devices(id) ON DELETE CASCADE,
	top_cpu   TEXT NOT NULL DEFAULT '[]',
	top_mem   TEXT NOT NULL DEFAULT '[]'
);

-- Opaque admin sessions are stored hashed so logout and expiry can revoke
-- them on the server. password_fp binds a session to the current password.
CREATE TABLE IF NOT EXISTS sessions (
	token_hash  TEXT PRIMARY KEY,
	password_fp TEXT NOT NULL,
	created_at  INTEGER NOT NULL,
	expires_at  INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_sessions_expires_at ON sessions(expires_at);
`

// ensureRetentionColumn adds devices.retention_override for databases created
// before schema v4. Existing machines keep NULL and inherit the global default.
func ensureRetentionColumn(ctx context.Context, tx *sql.Tx) error {
	var hasColumn int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM pragma_table_info('devices') WHERE name = 'retention_override'`).Scan(&hasColumn); err != nil {
		return fmt.Errorf("inspect retention schema: %w", err)
	}
	if hasColumn == 0 {
		if _, err := tx.ExecContext(ctx, `ALTER TABLE devices ADD COLUMN retention_override INTEGER`); err != nil {
			return fmt.Errorf("migrate retention override column: %w", err)
		}
	}
	return nil
}

// migrateCoveringIndexSQL swaps the old (device_id, ts) index for a covering
// index that also holds the columns read by series queries.
const migrateCoveringIndexSQL = `
CREATE INDEX IF NOT EXISTS idx_reports_device_ts_metrics ON reports(device_id, ts, id, cpu, mem, disk, load1);
DROP INDEX IF EXISTS idx_reports_device_ts;
`

// migratePrivacySQL adds per-machine enrollment keys and server-side sessions.
const migratePrivacySQL = `
ALTER TABLE devices ADD COLUMN enroll_key_hash TEXT;
CREATE UNIQUE INDEX IF NOT EXISTS idx_devices_enroll_key_hash ON devices(enroll_key_hash) WHERE enroll_key_hash IS NOT NULL;
CREATE TABLE IF NOT EXISTS sessions (
	token_hash  TEXT PRIMARY KEY,
	password_fp TEXT NOT NULL,
	created_at  INTEGER NOT NULL,
	expires_at  INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_sessions_expires_at ON sessions(expires_at);
`

type Store struct {
	db *sql.DB

	stmtMu sync.Mutex
	stmts  map[string]*sql.Stmt
}

type Settings struct {
	IntervalSeconds    int `json:"interval_seconds"`
	OfflineAfterMisses int `json:"offline_after_misses"`
	RetentionDays      int `json:"retention_days"`
	ConfigVersion      int `json:"config_version"`
}

type Device struct {
	ID                string
	Name              string
	TokenHash         string
	CreatedAt         int64
	LastSeen          *int64
	LastIP            string
	Hostname          string
	OS                string
	Kernel            string
	Arch              string
	AgentVersion      string
	IntervalOverride  *int
	RetentionOverride *int
}

type Process struct {
	Name string  `json:"name"`
	PID  int     `json:"pid"`
	CPU  float64 `json:"cpu"`
	Mem  int64   `json:"mem"`
}

type Report struct {
	TS        int64     `json:"ts"`
	CPU       float64   `json:"cpu"`
	Mem       float64   `json:"mem"`
	Disk      float64   `json:"disk"`
	MemUsed   int64     `json:"mem_used"`
	MemTotal  int64     `json:"mem_total"`
	DiskUsed  int64     `json:"disk_used"`
	DiskTotal int64     `json:"disk_total"`
	Load1     float64   `json:"load1"`
	Uptime    int64     `json:"uptime"`
	Cores     int       `json:"cores"`
	TopCPU    []Process `json:"top_cpu"`
	TopMem    []Process `json:"top_mem"`
}

// ReportInput is what an agent sends. The timestamp and identity always come
// from the hub side, never from the payload.
type ReportInput struct {
	CPU              float64   `json:"cpu"`
	Mem              float64   `json:"mem"`
	Disk             float64   `json:"disk"`
	MemUsed          int64     `json:"mem_used"`
	MemTotal         int64     `json:"mem_total"`
	DiskUsed         int64     `json:"disk_used"`
	DiskTotal        int64     `json:"disk_total"`
	Load1            float64   `json:"load1"`
	Uptime           int64     `json:"uptime"`
	Cores            int       `json:"cores"`
	TopCPU           []Process `json:"top_cpu"`
	TopMem           []Process `json:"top_mem"`
	ReportedInterval int       `json:"reported_interval"`
	AgentVersion     string    `json:"agent_version"`
}

func openStore(path string) (*Store, error) {
	if dir := filepath.Dir(path); dir != "." && dir != "" {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, fmt.Errorf("create database directory: %w", err)
		}
	}
	// _txlock=immediate makes write transactions take the SQLite write lock
	// at BEGIN, so concurrent writers wait on busy_timeout instead of failing
	// with SQLITE_BUSY_SNAPSHOT when upgrading a deferred read snapshot.
	dsn := "file:" + path + "?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=foreign_keys(1)&_pragma=synchronous(NORMAL)&_pragma=auto_vacuum(2)&_txlock=immediate"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	// WAL lets readers run concurrently with the single writer. A small pool
	// keeps long series reads from blocking dashboard polls and agent reports
	// behind one connection, while bounded idle conns cap per-conn SQLite page
	// caches. SQLite still serializes writes itself.
	db.SetMaxOpenConns(4)
	db.SetMaxIdleConns(4)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := db.PingContext(ctx); err != nil {
		db.Close()
		return nil, fmt.Errorf("open database: %w", err)
	}
	if err := migrate(ctx, db); err != nil {
		db.Close()
		return nil, err
	}
	if err := secureDBFiles(path); err != nil {
		db.Close()
		return nil, err
	}
	return &Store{db: db, stmts: make(map[string]*sql.Stmt)}, nil
}

// secureDBFiles keeps the database, WAL and shared-memory files readable only
// by the hub user. Existing WAL/SHM files are tightened too; future ones are
// created by SQLite with the database file's permissions.
func secureDBFiles(path string) error {
	for _, p := range []string{path, path + "-wal", path + "-shm"} {
		err := os.Chmod(p, 0o600)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("secure database file %s: %w", p, err)
		}
	}
	return nil
}

func migrate(ctx context.Context, db *sql.DB) error {
	var version int
	if err := db.QueryRowContext(ctx, `PRAGMA user_version`).Scan(&version); err != nil {
		return fmt.Errorf("read schema version: %w", err)
	}
	if version > schemaVersion {
		return fmt.Errorf("database schema version %d is newer than this build supports (%d)", version, schemaVersion)
	}
	if version == schemaVersion {
		return nil
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	switch version {
	case 0:
		// Fresh database: schemaSQL already includes every table and index.
		if _, err := tx.ExecContext(ctx, schemaSQL); err != nil {
			return fmt.Errorf("apply schema: %w", err)
		}
	case 1:
		// v1 -> v4: add per-machine enrollment keys + server-side sessions,
		// replace the old (device_id, ts) index with the covering index, and
		// add the per-machine retention override.
		if _, err := tx.ExecContext(ctx, migratePrivacySQL); err != nil {
			return fmt.Errorf("migrate v1 privacy schema: %w", err)
		}
		if _, err := tx.ExecContext(ctx, migrateCoveringIndexSQL); err != nil {
			return fmt.Errorf("migrate v1 covering index: %w", err)
		}
		if err := ensureRetentionColumn(ctx, tx); err != nil {
			return err
		}
	case 2:
		// A v2 database may come from either the privacy-only migration
		// (enrollment keys + sessions) or the covering-index-only migration.
		// Apply whichever half is missing so both upgrade cleanly.
		var hasEnrollColumn int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM pragma_table_info('devices') WHERE name = 'enroll_key_hash'`).Scan(&hasEnrollColumn); err != nil {
			return fmt.Errorf("inspect v2 schema: %w", err)
		}
		if hasEnrollColumn == 0 {
			if _, err := tx.ExecContext(ctx, `ALTER TABLE devices ADD COLUMN enroll_key_hash TEXT`); err != nil {
				return fmt.Errorf("migrate v2 enrollment column: %w", err)
			}
		}
		if _, err := tx.ExecContext(ctx, `
			CREATE UNIQUE INDEX IF NOT EXISTS idx_devices_enroll_key_hash ON devices(enroll_key_hash) WHERE enroll_key_hash IS NOT NULL;
			CREATE TABLE IF NOT EXISTS sessions (
				token_hash  TEXT PRIMARY KEY,
				password_fp TEXT NOT NULL,
				created_at  INTEGER NOT NULL,
				expires_at  INTEGER NOT NULL
			);
			CREATE INDEX IF NOT EXISTS idx_sessions_expires_at ON sessions(expires_at);`); err != nil {
			return fmt.Errorf("migrate v2 privacy schema: %w", err)
		}
		if _, err := tx.ExecContext(ctx, migrateCoveringIndexSQL); err != nil {
			return fmt.Errorf("migrate v2 covering index: %w", err)
		}
		if err := ensureRetentionColumn(ctx, tx); err != nil {
			return err
		}
	case 3:
		// v3 -> v4: add the per-machine retention override column.
		if err := ensureRetentionColumn(ctx, tx); err != nil {
			return err
		}
	default:
		return fmt.Errorf("no migration path from database schema version %d", version)
	}
	if _, err := tx.ExecContext(ctx, fmt.Sprintf(`PRAGMA user_version = %d`, schemaVersion)); err != nil {
		return fmt.Errorf("set schema version: %w", err)
	}
	return tx.Commit()
}

func (s *Store) Close() error {
	s.stmtMu.Lock()
	stmts := s.stmts
	s.stmts = nil
	s.stmtMu.Unlock()
	for _, st := range stmts {
		_ = st.Close()
	}
	return s.db.Close()
}

// prepared returns a cached prepared statement for key, preparing query on
// first use. Caching matters because SQLite has to parse and compile every
// statement it receives, and this hub runs a handful of hot read queries on
// every dashboard poll. Keys are a bounded set (fixed queries plus series
// bucket counts of at most a couple hundred), so the cache cannot grow without
// bound. Statements are safe for concurrent use and closed in Store.Close.
func (s *Store) prepared(ctx context.Context, key, query string) (*sql.Stmt, error) {
	s.stmtMu.Lock()
	st := s.stmts[key]
	s.stmtMu.Unlock()
	if st != nil {
		return st, nil
	}
	st, err := s.db.PrepareContext(ctx, query)
	if err != nil {
		return nil, err
	}
	s.stmtMu.Lock()
	if existing := s.stmts[key]; existing != nil {
		s.stmtMu.Unlock()
		_ = st.Close()
		return existing, nil
	}
	if s.stmts == nil {
		s.stmts = make(map[string]*sql.Stmt)
	}
	s.stmts[key] = st
	s.stmtMu.Unlock()
	return st, nil
}

const settingsSQL = `SELECT key, value FROM settings`

func (s *Store) GetSettings(ctx context.Context) (Settings, error) {
	out := Settings{IntervalSeconds: 30, OfflineAfterMisses: 3, RetentionDays: 30, ConfigVersion: 1}
	stmt, err := s.prepared(ctx, "settings", settingsSQL)
	if err != nil {
		return out, err
	}
	rows, err := stmt.QueryContext(ctx)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var key string
		var value int
		if err := rows.Scan(&key, &value); err != nil {
			return out, err
		}
		switch key {
		case "interval_seconds":
			out.IntervalSeconds = value
		case "offline_after_misses":
			out.OfflineAfterMisses = value
		case "retention_days":
			out.RetentionDays = value
		case "config_version":
			out.ConfigVersion = value
		}
	}
	return out, rows.Err()
}

func (s *Store) UpdateSettings(ctx context.Context, in Settings) (Settings, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Settings{}, err
	}
	defer tx.Rollback()
	stmts := []struct {
		key string
		val int
	}{
		{"interval_seconds", in.IntervalSeconds},
		{"offline_after_misses", in.OfflineAfterMisses},
		{"retention_days", in.RetentionDays},
	}
	for _, st := range stmts {
		if _, err := tx.ExecContext(ctx, `UPDATE settings SET value = ? WHERE key = ?`, st.val, st.key); err != nil {
			return Settings{}, err
		}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE settings SET value = value + 1 WHERE key = 'config_version'`); err != nil {
		return Settings{}, err
	}
	if err := tx.Commit(); err != nil {
		return Settings{}, err
	}
	return s.GetSettings(ctx)
}

func effectiveInterval(dev Device, settings Settings) int {
	if dev.IntervalOverride != nil && *dev.IntervalOverride > 0 {
		return *dev.IntervalOverride
	}
	return settings.IntervalSeconds
}

// validRetentionDays accepts Forever (0) and finite windows from 1 to
// maxRetentionDays days.
func validRetentionDays(days int) bool {
	return days == retentionForever || (days >= 1 && days <= maxRetentionDays)
}

// effectiveRetentionDays returns the retention that applies to one device:
// its own override when set, otherwise the global default. Zero means Forever.
func effectiveRetentionDays(dev Device, settings Settings) int {
	if dev.RetentionOverride != nil {
		return *dev.RetentionOverride
	}
	return settings.RetentionDays
}

func deviceStatus(dev Device, settings Settings, now int64) string {
	if dev.LastSeen == nil {
		return "pending"
	}
	limit := int64(effectiveInterval(dev, settings)) * int64(settings.OfflineAfterMisses)
	if now-*dev.LastSeen > limit {
		return "offline"
	}
	return "online"
}

func randomHex(nBytes int) (string, error) {
	b := make([]byte, nBytes)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

func newDeviceID() (string, error) {
	return randomHex(8)
}

// placeholderTokenHash stores an unusable value in the unique token_hash
// column while a machine has no device token (pending enrollment or after its
// install key was rotated). Real token hashes are 64 hex characters, so a
// colon-prefixed placeholder can never match a presented bearer token.
func placeholderTokenHash(prefix string) (string, error) {
	v, err := randomHex(16)
	if err != nil {
		return "", err
	}
	return prefix + v, nil
}

type EnrollMeta struct {
	TokenHash    string
	Hostname     string
	OS           string
	Kernel       string
	Arch         string
	AgentVersion string
	LastIP       string
}

// CreateDevice adds a machine in the "pending" state before its agent has
// enrolled. The caller supplies the hash of the machine's own enrollment key.
func (s *Store) CreateDevice(ctx context.Context, name, enrollKeyHash string, now int64) (*Device, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	var existing string
	err = tx.QueryRowContext(ctx, `SELECT id FROM devices WHERE name = ? COLLATE NOCASE`, name).Scan(&existing)
	if err == nil {
		return nil, ErrNameTaken
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return nil, err
	}
	id, err := newDeviceID()
	if err != nil {
		return nil, err
	}
	tokenHash, err := placeholderTokenHash("pending:")
	if err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO devices (id, name, token_hash, enroll_key_hash, created_at) VALUES (?, ?, ?, ?, ?)`,
		id, name, tokenHash, enrollKeyHash, now); err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "unique") {
			return nil, ErrNameTaken
		}
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return s.GetDevice(ctx, id)
}

// BindDevice records an agent's first contact (or re-enrollment with the same
// machine key): it issues a fresh device token and stores host metadata.
// enrollKeyHash must be the hash of the key the caller presented; matching it
// in the UPDATE makes the single-use consume atomic with key rotation, so an
// in-flight request using a just-revoked key cannot bind after the rotation.
func (s *Store) BindDevice(ctx context.Context, id, enrollKeyHash string, meta EnrollMeta) (*Device, error) {
	// Enrollment keys are single-use: clear the key hash in the same statement
	// that installs the device token, so a key can never be replayed.
	res, err := s.db.ExecContext(ctx, `
		UPDATE devices SET token_hash = ?, enroll_key_hash = NULL, hostname = ?, os = ?, kernel = ?, arch = ?, agent_version = ?, last_ip = ?
		WHERE id = ? AND enroll_key_hash = ?`,
		meta.TokenHash, meta.Hostname, meta.OS, meta.Kernel, meta.Arch, meta.AgentVersion, meta.LastIP, id, enrollKeyHash)
	if err != nil {
		return nil, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, ErrNotFound
	}
	return s.GetDevice(ctx, id)
}

// RotateEnrollKey issues a new key for one machine and revokes its current
// device token, so the machine returns to "pending" until its agent is
// reinstalled with the new install command.
func (s *Store) RotateEnrollKey(ctx context.Context, id, enrollKeyHash string) (*Device, error) {
	revoked, err := placeholderTokenHash("revoked:")
	if err != nil {
		return nil, err
	}
	res, err := s.db.ExecContext(ctx, `
		UPDATE devices SET enroll_key_hash = ?, token_hash = ?, last_seen = NULL, last_ip = ''
		WHERE id = ?`, enrollKeyHash, revoked, id)
	if err != nil {
		return nil, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, ErrNotFound
	}
	return s.GetDevice(ctx, id)
}

type scanner interface {
	Scan(dest ...any) error
}

const deviceColumns = `id, name, token_hash, created_at, last_seen, last_ip, hostname, os, kernel, arch, agent_version, interval_override, retention_override`

func scanDevice(sc scanner) (Device, error) {
	var d Device
	var lastSeen, intervalOverride, retentionOverride sql.NullInt64
	err := sc.Scan(&d.ID, &d.Name, &d.TokenHash, &d.CreatedAt, &lastSeen, &d.LastIP, &d.Hostname, &d.OS, &d.Kernel, &d.Arch, &d.AgentVersion, &intervalOverride, &retentionOverride)
	if err != nil {
		return d, err
	}
	if lastSeen.Valid {
		v := lastSeen.Int64
		d.LastSeen = &v
	}
	if intervalOverride.Valid {
		v := int(intervalOverride.Int64)
		d.IntervalOverride = &v
	}
	if retentionOverride.Valid {
		v := int(retentionOverride.Int64)
		d.RetentionOverride = &v
	}
	return d, nil
}

const (
	deviceByIDSQL        = `SELECT ` + deviceColumns + ` FROM devices WHERE id = ?`
	deviceByTokenSQL     = `SELECT ` + deviceColumns + ` FROM devices WHERE token_hash = ?`
	deviceByEnrollKeySQL = `SELECT ` + deviceColumns + ` FROM devices WHERE enroll_key_hash = ?`
	listDevicesSQL       = `SELECT ` + deviceColumns + ` FROM devices ORDER BY name COLLATE NOCASE ASC`
)

func (s *Store) GetDevice(ctx context.Context, id string) (*Device, error) {
	stmt, err := s.prepared(ctx, "device-by-id", deviceByIDSQL)
	if err != nil {
		return nil, err
	}
	d, err := scanDevice(stmt.QueryRowContext(ctx, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &d, nil
}

func (s *Store) GetDeviceByTokenHash(ctx context.Context, hash string) (*Device, error) {
	stmt, err := s.prepared(ctx, "device-by-token", deviceByTokenSQL)
	if err != nil {
		return nil, err
	}
	d, err := scanDevice(stmt.QueryRowContext(ctx, hash))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &d, nil
}

func (s *Store) GetDeviceByEnrollKeyHash(ctx context.Context, hash string) (*Device, error) {
	if hash == "" {
		return nil, ErrNotFound
	}
	stmt, err := s.prepared(ctx, "device-by-enroll-key", deviceByEnrollKeySQL)
	if err != nil {
		return nil, err
	}
	d, err := scanDevice(stmt.QueryRowContext(ctx, hash))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &d, nil
}

func (s *Store) ListDevices(ctx context.Context) ([]Device, error) {
	stmt, err := s.prepared(ctx, "list-devices", listDevicesSQL)
	if err != nil {
		return nil, err
	}
	rows, err := stmt.QueryContext(ctx)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Device{}
	for rows.Next() {
		d, err := scanDevice(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

func (s *Store) UpdateDevice(ctx context.Context, id string, name *string, intervalSet bool, intervalOverride *int, retentionSet bool, retentionOverride *int) (*Device, error) {
	dev, err := s.GetDevice(ctx, id)
	if err != nil {
		return nil, err
	}
	if name != nil {
		var other string
		err := s.db.QueryRowContext(ctx, `SELECT id FROM devices WHERE name = ? COLLATE NOCASE AND id <> ?`, *name, id).Scan(&other)
		if err == nil {
			return nil, ErrNameTaken
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return nil, err
		}
		dev.Name = *name
	}
	if intervalSet {
		dev.IntervalOverride = intervalOverride
	}
	if retentionSet {
		dev.RetentionOverride = retentionOverride
	}
	if _, err := s.db.ExecContext(ctx, `UPDATE devices SET name = ?, interval_override = ?, retention_override = ? WHERE id = ?`,
		dev.Name, nullableInt(dev.IntervalOverride), nullableInt(dev.RetentionOverride), id); err != nil {
		if strings.Contains(strings.ToLower(err.Error()), "unique") {
			return nil, ErrNameTaken
		}
		return nil, err
	}
	return s.GetDevice(ctx, id)
}

func nullableInt(v *int) any {
	if v == nil {
		return nil
	}
	return *v
}

func (s *Store) DeleteDevice(ctx context.Context, id string) (bool, error) {
	res, err := s.db.ExecContext(ctx, `DELETE FROM devices WHERE id = ?`, id)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

const (
	insertReportSQL = `
		INSERT INTO reports (device_id, ts, cpu, mem, disk, mem_used, mem_total, disk_used, disk_total, load1, uptime, cores)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`
	upsertProcessesSQL = `
		INSERT INTO device_processes (device_id, top_cpu, top_mem) VALUES (?, ?, ?)
		ON CONFLICT(device_id) DO UPDATE SET top_cpu = excluded.top_cpu, top_mem = excluded.top_mem`
	updateDeviceSeenSQL = `UPDATE devices SET last_seen = ?, last_ip = ?, agent_version = CASE WHEN ? <> '' THEN ? ELSE agent_version END WHERE id = ? AND token_hash = ?`
)

func (s *Store) SaveReport(ctx context.Context, deviceID, tokenHash, ip, agentVersion string, rep ReportInput, now int64) error {
	topCPU, err := json.Marshal(nonNilProcesses(rep.TopCPU))
	if err != nil {
		return err
	}
	topMem, err := json.Marshal(nonNilProcesses(rep.TopMem))
	if err != nil {
		return err
	}
	// Ingest runs for every agent check-in, so reuse prepared write statements
	// instead of making SQLite parse and compile three statements per report.
	insertStmt, err := s.prepared(ctx, "save-report", insertReportSQL)
	if err != nil {
		return err
	}
	processStmt, err := s.prepared(ctx, "save-processes", upsertProcessesSQL)
	if err != nil {
		return err
	}
	deviceStmt, err := s.prepared(ctx, "save-device-seen", updateDeviceSeenSQL)
	if err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// Verify the presented token is still the machine's active token in the
	// same transaction that writes the report. This closes the window where a
	// token rotated/revoked (or a machine deleted) after authentication could
	// still persist one more report and mark a re-keyed machine online.
	res, err := tx.StmtContext(ctx, deviceStmt).ExecContext(ctx, now, ip, agentVersion, agentVersion, deviceID, tokenHash)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	if _, err := tx.StmtContext(ctx, insertStmt).ExecContext(ctx,
		deviceID, now, rep.CPU, rep.Mem, rep.Disk, rep.MemUsed, rep.MemTotal, rep.DiskUsed, rep.DiskTotal, rep.Load1, rep.Uptime, rep.Cores); err != nil {
		return err
	}
	if _, err := tx.StmtContext(ctx, processStmt).ExecContext(ctx, deviceID, string(topCPU), string(topMem)); err != nil {
		return err
	}
	return tx.Commit()
}

func nonNilProcesses(p []Process) []Process {
	if p == nil {
		return []Process{}
	}
	return p
}

const latestReportSQL = `
	SELECT r.ts, r.cpu, r.mem, r.disk, r.mem_used, r.mem_total, r.disk_used, r.disk_total, r.load1, r.uptime, r.cores,
	       COALESCE(p.top_cpu, '[]'), COALESCE(p.top_mem, '[]')
	FROM reports r LEFT JOIN device_processes p ON p.device_id = r.device_id
	WHERE r.device_id = ? ORDER BY r.ts DESC, r.id DESC LIMIT 1`

func (s *Store) GetLatestReport(ctx context.Context, deviceID string) (*Report, error) {
	var r Report
	var topCPU, topMem string
	stmt, err := s.prepared(ctx, "latest-report", latestReportSQL)
	if err != nil {
		return nil, err
	}
	err = stmt.QueryRowContext(ctx, deviceID).
		Scan(&r.TS, &r.CPU, &r.Mem, &r.Disk, &r.MemUsed, &r.MemTotal, &r.DiskUsed, &r.DiskTotal, &r.Load1, &r.Uptime, &r.Cores, &topCPU, &topMem)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	r.TopCPU = []Process{}
	r.TopMem = []Process{}
	_ = json.Unmarshal([]byte(topCPU), &r.TopCPU)
	_ = json.Unmarshal([]byte(topMem), &r.TopMem)
	if r.TopCPU == nil {
		r.TopCPU = []Process{}
	}
	if r.TopMem == nil {
		r.TopMem = []Process{}
	}
	return &r, nil
}

func (s *Store) CreateSession(ctx context.Context, tokenHash, passwordFP string, now, expiresAt int64) error {
	_, err := s.db.ExecContext(ctx, `INSERT INTO sessions (token_hash, password_fp, created_at, expires_at) VALUES (?, ?, ?, ?)`,
		tokenHash, passwordFP, now, expiresAt)
	return err
}

// SessionValid reports whether a session token is still active for the
// current admin password. Expired sessions and sessions created under a
// different password are rejected (and removed).
func (s *Store) SessionValid(ctx context.Context, tokenHash, passwordFP string, now int64) (bool, error) {
	var fp string
	var expiresAt int64
	err := s.db.QueryRowContext(ctx, `SELECT password_fp, expires_at FROM sessions WHERE token_hash = ?`, tokenHash).Scan(&fp, &expiresAt)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if expiresAt <= now || subtle.ConstantTimeCompare([]byte(fp), []byte(passwordFP)) != 1 {
		_, _ = s.db.ExecContext(ctx, `DELETE FROM sessions WHERE token_hash = ?`, tokenHash)
		return false, nil
	}
	return true, nil
}

func (s *Store) DeleteSession(ctx context.Context, tokenHash string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM sessions WHERE token_hash = ?`, tokenHash)
	return err
}

func (s *Store) DeleteExpiredSessions(ctx context.Context, now int64) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM sessions WHERE expires_at <= ?`, now)
	return err
}

// PruneExpiredReports removes reports older than each machine's effective
// retention window as of now (Unix seconds). Machines with an override use it;
// the rest follow the global retention_days setting. Devices with Forever
// retention (0) are skipped and never pruned.
func (s *Store) PruneExpiredReports(ctx context.Context, now int64) (int64, error) {
	settings, err := s.GetSettings(ctx)
	if err != nil {
		return 0, err
	}
	devices, err := s.ListDevices(ctx)
	if err != nil {
		return 0, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	var total int64
	for _, dev := range devices {
		days := effectiveRetentionDays(dev, settings)
		if days == retentionForever {
			continue
		}
		if days < 1 {
			days = 1
		}
		cutoff := now - int64(days)*daySeconds
		res, err := tx.ExecContext(ctx, `DELETE FROM reports WHERE device_id = ? AND ts < ?`, dev.ID, cutoff)
		if err != nil {
			return 0, err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return 0, err
		}
		total += n
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return total, nil
}

func (s *Store) cleanupLoop(ctx context.Context, logger *slog.Logger) {
	run := func() {
		now := time.Now().Unix()
		n, err := s.PruneExpiredReports(ctx, now)
		if err != nil {
			if ctx.Err() == nil {
				logger.Error("retention: prune reports", "err", err)
			}
		} else if n > 0 {
			logger.Info("retention: pruned old reports", "rows", n)
			if _, err := s.db.ExecContext(ctx, `PRAGMA incremental_vacuum`); err != nil && ctx.Err() == nil {
				logger.Warn("retention: incremental vacuum", "err", err)
			}
		}
		if err := s.DeleteExpiredSessions(ctx, now); err != nil && ctx.Err() == nil {
			logger.Warn("sessions: cleanup", "err", err)
		}
	}
	run()
	ticker := time.NewTicker(10 * time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			run()
		}
	}
}
