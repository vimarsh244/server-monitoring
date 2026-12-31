package main

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

var (
	ErrNotFound  = errors.New("not found")
	ErrNameTaken = errors.New("a machine with that name already exists")
)

const schemaVersion = 1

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
	created_at        INTEGER NOT NULL,
	last_seen         INTEGER,
	last_ip           TEXT NOT NULL DEFAULT '',
	hostname          TEXT NOT NULL DEFAULT '',
	os                TEXT NOT NULL DEFAULT '',
	kernel            TEXT NOT NULL DEFAULT '',
	arch              TEXT NOT NULL DEFAULT '',
	agent_version     TEXT NOT NULL DEFAULT '',
	interval_override INTEGER
);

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
CREATE INDEX IF NOT EXISTS idx_reports_device_ts ON reports(device_id, ts);
CREATE INDEX IF NOT EXISTS idx_reports_ts ON reports(ts);

-- Only the newest process list is useful, so it lives outside the history
-- table. This keeps each historical report tiny (~100 bytes).
CREATE TABLE IF NOT EXISTS device_processes (
	device_id TEXT PRIMARY KEY REFERENCES devices(id) ON DELETE CASCADE,
	top_cpu   TEXT NOT NULL DEFAULT '[]',
	top_mem   TEXT NOT NULL DEFAULT '[]'
);
`

type Store struct {
	db *sql.DB
}

type Settings struct {
	IntervalSeconds    int `json:"interval_seconds"`
	OfflineAfterMisses int `json:"offline_after_misses"`
	RetentionDays      int `json:"retention_days"`
	ConfigVersion      int `json:"config_version"`
}

type Device struct {
	ID               string
	Name             string
	TokenHash        string
	CreatedAt        int64
	LastSeen         *int64
	LastIP           string
	Hostname         string
	OS               string
	Kernel           string
	Arch             string
	AgentVersion     string
	IntervalOverride *int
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
	dsn := "file:" + path + "?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)&_pragma=foreign_keys(1)&_pragma=synchronous(NORMAL)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	// One connection keeps SQLite writes serialized, which is plenty for a
	// personal fleet and avoids SQLITE_BUSY retries entirely.
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)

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
	return &Store{db: db}, nil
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
	if _, err := tx.ExecContext(ctx, schemaSQL); err != nil {
		return fmt.Errorf("apply schema: %w", err)
	}
	if _, err := tx.ExecContext(ctx, fmt.Sprintf(`PRAGMA user_version = %d`, schemaVersion)); err != nil {
		return fmt.Errorf("set schema version: %w", err)
	}
	return tx.Commit()
}

func (s *Store) Close() error { return s.db.Close() }

func (s *Store) GetSettings(ctx context.Context) (Settings, error) {
	out := Settings{IntervalSeconds: 30, OfflineAfterMisses: 3, RetentionDays: 30, ConfigVersion: 1}
	rows, err := s.db.QueryContext(ctx, `SELECT key, value FROM settings`)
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

func newDeviceID() (string, error) {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// EnrollDevice creates a machine, or rotates the token of the machine with
// the same name (which keeps its history when an agent is reinstalled).
func (s *Store) EnrollDevice(ctx context.Context, meta EnrollMeta) (Device, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Device{}, err
	}
	defer tx.Rollback()

	var id string
	err = tx.QueryRowContext(ctx, `SELECT id FROM devices WHERE name = ? COLLATE NOCASE`, meta.Name).Scan(&id)
	switch {
	case err == nil:
		if _, err := tx.ExecContext(ctx, `
			UPDATE devices SET token_hash = ?, hostname = ?, os = ?, kernel = ?, arch = ?, agent_version = ?, last_ip = ?
			WHERE id = ?`,
			meta.TokenHash, meta.Hostname, meta.OS, meta.Kernel, meta.Arch, meta.AgentVersion, meta.LastIP, id); err != nil {
			return Device{}, err
		}
	case errors.Is(err, sql.ErrNoRows):
		id, err = newDeviceID()
		if err != nil {
			return Device{}, err
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO devices (id, name, token_hash, created_at, last_ip, hostname, os, kernel, arch, agent_version)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			id, meta.Name, meta.TokenHash, meta.Now, meta.LastIP, meta.Hostname, meta.OS, meta.Kernel, meta.Arch, meta.AgentVersion); err != nil {
			return Device{}, err
		}
	default:
		return Device{}, err
	}
	if err := tx.Commit(); err != nil {
		return Device{}, err
	}
	dev, err := s.GetDevice(ctx, id)
	if err != nil {
		return Device{}, err
	}
	return *dev, nil
}

type EnrollMeta struct {
	Name         string
	TokenHash    string
	Hostname     string
	OS           string
	Kernel       string
	Arch         string
	AgentVersion string
	LastIP       string
	Now          int64
}

type scanner interface {
	Scan(dest ...any) error
}

const deviceColumns = `id, name, token_hash, created_at, last_seen, last_ip, hostname, os, kernel, arch, agent_version, interval_override`

func scanDevice(sc scanner) (Device, error) {
	var d Device
	var lastSeen, override sql.NullInt64
	err := sc.Scan(&d.ID, &d.Name, &d.TokenHash, &d.CreatedAt, &lastSeen, &d.LastIP, &d.Hostname, &d.OS, &d.Kernel, &d.Arch, &d.AgentVersion, &override)
	if err != nil {
		return d, err
	}
	if lastSeen.Valid {
		v := lastSeen.Int64
		d.LastSeen = &v
	}
	if override.Valid {
		v := int(override.Int64)
		d.IntervalOverride = &v
	}
	return d, nil
}

func (s *Store) GetDevice(ctx context.Context, id string) (*Device, error) {
	d, err := scanDevice(s.db.QueryRowContext(ctx, `SELECT `+deviceColumns+` FROM devices WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &d, nil
}

func (s *Store) GetDeviceByTokenHash(ctx context.Context, hash string) (*Device, error) {
	d, err := scanDevice(s.db.QueryRowContext(ctx, `SELECT `+deviceColumns+` FROM devices WHERE token_hash = ?`, hash))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return &d, nil
}

func (s *Store) ListDevices(ctx context.Context) ([]Device, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+deviceColumns+` FROM devices ORDER BY name COLLATE NOCASE ASC`)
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

func (s *Store) UpdateDevice(ctx context.Context, id string, name *string, intervalSet bool, intervalOverride *int) (*Device, error) {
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
	if _, err := s.db.ExecContext(ctx, `UPDATE devices SET name = ?, interval_override = ? WHERE id = ?`, dev.Name, nullableInt(dev.IntervalOverride), id); err != nil {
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

func (s *Store) SaveReport(ctx context.Context, deviceID, ip, agentVersion string, rep ReportInput, now int64) error {
	topCPU, err := json.Marshal(nonNilProcesses(rep.TopCPU))
	if err != nil {
		return err
	}
	topMem, err := json.Marshal(nonNilProcesses(rep.TopMem))
	if err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO reports (device_id, ts, cpu, mem, disk, mem_used, mem_total, disk_used, disk_total, load1, uptime, cores)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		deviceID, now, rep.CPU, rep.Mem, rep.Disk, rep.MemUsed, rep.MemTotal, rep.DiskUsed, rep.DiskTotal, rep.Load1, rep.Uptime, rep.Cores); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO device_processes (device_id, top_cpu, top_mem) VALUES (?, ?, ?)
		ON CONFLICT(device_id) DO UPDATE SET top_cpu = excluded.top_cpu, top_mem = excluded.top_mem`,
		deviceID, string(topCPU), string(topMem)); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE devices SET last_seen = ?, last_ip = ?, agent_version = CASE WHEN ? <> '' THEN ? ELSE agent_version END WHERE id = ?`,
		now, ip, agentVersion, agentVersion, deviceID); err != nil {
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

func (s *Store) GetLatestReport(ctx context.Context, deviceID string) (*Report, error) {
	var r Report
	var topCPU, topMem string
	err := s.db.QueryRowContext(ctx, `
		SELECT r.ts, r.cpu, r.mem, r.disk, r.mem_used, r.mem_total, r.disk_used, r.disk_total, r.load1, r.uptime, r.cores,
		       COALESCE(p.top_cpu, '[]'), COALESCE(p.top_mem, '[]')
		FROM reports r LEFT JOIN device_processes p ON p.device_id = r.device_id
		WHERE r.device_id = ? ORDER BY r.ts DESC, r.id DESC LIMIT 1`, deviceID).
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

func (s *Store) PruneReports(ctx context.Context, olderThan int64) (int64, error) {
	res, err := s.db.ExecContext(ctx, `DELETE FROM reports WHERE ts < ?`, olderThan)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

func (s *Store) cleanupLoop(ctx context.Context, logger *slog.Logger) {
	run := func() {
		settings, err := s.GetSettings(ctx)
		if err != nil {
			if ctx.Err() == nil {
				logger.Error("retention: read settings", "err", err)
			}
			return
		}
		cutoff := time.Now().Unix() - int64(settings.RetentionDays)*86400
		n, err := s.PruneReports(ctx, cutoff)
		if err != nil {
			if ctx.Err() == nil {
				logger.Error("retention: prune reports", "err", err)
			}
			return
		}
		if n > 0 {
			logger.Info("retention: pruned old reports", "rows", n, "older_than_days", settings.RetentionDays)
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
