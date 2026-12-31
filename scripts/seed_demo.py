#!/usr/bin/env python3
"""Fill a Vitals SQLite database with a believable demo fleet.

This is a local development / screenshot helper, not part of the hub runtime.
It writes directly to the database, so stop the hub first (or point VITALS_DB at
a fresh file) and run:

    python3 scripts/seed_demo.py /tmp/vitals-demo.db

The generated fleet has four machines and 30 days of reports at 30s intervals:
  - atlas-01   cloud VM, online
  - studio-vm  self-hosted VM, online
  - pixel-8    Android phone running Termux, online
  - home-pi    Raspberry Pi, offline for the last 47 minutes

Timestamps end at the moment you run the script, so run it right before you
open the dashboard or take screenshots (online machines go offline after the
normal 3 missed check-ins, i.e. 90 seconds of silence).
"""

import json
import math
import os
import random
import sqlite3
import sys
import time

SCHEMA = """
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
CREATE INDEX IF NOT EXISTS idx_reports_device_ts_metrics ON reports(device_id, ts, id, cpu, mem, disk, load1);
CREATE INDEX IF NOT EXISTS idx_reports_ts ON reports(ts);
CREATE TABLE IF NOT EXISTS device_processes (
    device_id TEXT PRIMARY KEY REFERENCES devices(id) ON DELETE CASCADE,
    top_cpu   TEXT NOT NULL DEFAULT '[]',
    top_mem   TEXT NOT NULL DEFAULT '[]'
);
CREATE TABLE IF NOT EXISTS sessions (
    token_hash  TEXT PRIMARY KEY,
    password_fp TEXT NOT NULL,
    created_at  INTEGER NOT NULL,
    expires_at  INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_sessions_expires_at ON sessions(expires_at);
PRAGMA user_version = 4;
"""

GIB = 1024 ** 3
MIB = 1024 ** 2
STEP = 30
DAYS = 30
SAMPLES = DAYS * 86400 // STEP

def clamp(v, lo, hi):
    return max(lo, min(hi, v))


def proc(name, pid, cpu, mem_mib):
    return {"name": name, "pid": pid, "cpu": round(cpu, 2), "mem": int(mem_mib * MIB)}


DEVICES = [
    {
        "id": "a1b2c3d4e5f60718",
        "name": "atlas-01",
        "hostname": "atlas-01",
        "os": "Ubuntu 24.04 LTS",
        "kernel": "6.8.0-51-generic",
        "arch": "amd64",
        "last_ip": "10.0.4.12",
        "cores": 16,
        "mem_total": 64 * GIB,
        "disk_total": 512 * GIB,
        "cpu": (21.0, 5.5, 2.0),
        "mem": (58.0, 1.1, 0.05),
        "disk": (61.2, 62.6),
        "uptime": 18 * 86400 + 7 * 3600 + 42 * 60,
        "load_factor": 0.22,
        "top_cpu": [
            ("postgres", 1421, 4.4, 6840),
            ("node", 2218, 2.6, 1420),
            ("caddy", 911, 0.9, 98),
            ("redis-server", 1338, 0.6, 322),
            ("vitals-agent", 4812, 0.1, 14),
        ],
        "top_mem": [
            ("postgres", 1421, 4.4, 6840),
            ("node", 2218, 2.6, 1420),
            ("redis-server", 1338, 0.6, 322),
            ("caddy", 911, 0.9, 98),
            ("vitals-agent", 4812, 0.1, 14),
        ],
    },
    {
        "id": "b2c3d4e5f6071829",
        "name": "studio-vm",
        "hostname": "studio-vm",
        "os": "Debian 12 (bookworm)",
        "kernel": "6.1.0-28-amd64",
        "arch": "amd64",
        "last_ip": "10.0.4.28",
        "cores": 4,
        "mem_total": 8 * GIB,
        "disk_total": 80 * GIB,
        "cpu": (8.5, 3.4, 1.5),
        "mem": (41.0, 1.3, 0.04),
        "disk": (36.4, 37.6),
        "uptime": 6 * 86400 + 2 * 3600 + 15 * 60,
        "load_factor": 0.18,
        "top_cpu": [
            ("node", 1442, 2.2, 2140),
            ("caddy", 702, 0.6, 176),
            ("vitals-agent", 3188, 0.1, 12),
            ("sshd", 2901, 0.1, 8),
            ("systemd-journal", 412, 0.2, 24),
        ],
        "top_mem": [
            ("node", 1442, 2.2, 2140),
            ("caddy", 702, 0.6, 176),
            ("systemd-journal", 412, 0.2, 24),
            ("vitals-agent", 3188, 0.1, 12),
            ("sshd", 2901, 0.1, 8),
        ],
    },
    {
        "id": "c3d4e5f60718293a",
        "name": "pixel-8",
        "hostname": "pixel-8",
        "os": "Android 16 (Termux)",
        "kernel": "6.1.75-android15-8-g7f2a1c",
        "arch": "arm64",
        "last_ip": "192.168.1.42",
        "cores": 8,
        "mem_total": 8 * GIB,
        "disk_total": 128 * GIB,
        "cpu": (12.0, 4.3, 2.2),
        "mem": (59.0, 1.8, 0.05),
        "disk": (71.2, 71.9),
        "uptime": 2 * 86400 + 9 * 3600 + 5 * 60,
        "load_factor": 0.24,
        "top_cpu": [
            ("vitals-agent", 8421, 0.3, 16),
            ("sshd", 8066, 0.1, 9),
            ("bash", 8190, 0.1, 6),
            ("sh", 12044, 0.0, 3),
            ("logcat", 7710, 0.1, 11),
        ],
        "top_mem": [
            ("vitals-agent", 8421, 0.3, 16),
            ("logcat", 7710, 0.1, 11),
            ("sshd", 8066, 0.1, 9),
            ("bash", 8190, 0.1, 6),
            ("sh", 12044, 0.0, 3),
        ],
    },
    {
        "id": "d4e5f60718293a4b",
        "name": "home-pi",
        "hostname": "home-pi",
        "os": "Raspberry Pi OS 12 (bookworm)",
        "kernel": "6.6.31+rpt-rpi-v8",
        "arch": "arm64",
        "last_ip": "192.168.1.24",
        "cores": 4,
        "mem_total": 4 * GIB,
        "disk_total": 32 * GIB,
        "cpu": (7.5, 2.6, 1.4),
        "mem": (36.0, 1.0, 0.02),
        "disk": (45.8, 46.4),
        "uptime": 41 * 86400 + 3 * 3600 + 18 * 60,
        "load_factor": 0.2,
        "offline_for": 47 * 60,
        "top_cpu": [
            ("pihole-FTL", 684, 1.1, 182),
            ("vitals-agent", 2740, 0.1, 11),
            ("caddy", 812, 0.2, 46),
            ("sshd", 2210, 0.1, 7),
            ("systemd", 1, 0.0, 9),
        ],
        "top_mem": [
            ("pihole-FTL", 684, 1.1, 182),
            ("caddy", 812, 0.2, 46),
            ("vitals-agent", 2740, 0.1, 11),
            ("systemd", 1, 0.0, 9),
            ("sshd", 2210, 0.1, 7),
        ],
    },
]


def cpu_at(rng, i, base, amp, noise, now_hour):
    """Realistic smoothed CPU percentage around a daily rhythm."""
    phase = 2 * math.pi * ((now_hour - 15.0) / 24.0)
    daily = math.sin(phase - (SAMPLES - i) * STEP * 2 * math.pi / 86400.0) * amp
    wobble = 1.6 * math.sin(i / 37.0) + 0.9 * math.sin(i / 11.0 + 1.3)
    v = base + daily + wobble + rng.gauss(0, noise)
    if rng.random() < 0.0025:
        v += rng.uniform(14, 30)
    return v


def mem_at(rng, i, base, amp, drift, n, shift=0.0):
    slow = math.sin(i / (n / 7.0) + shift) * amp
    walk = drift * math.sin(i / (n / 2.3) + 0.6)
    noise = rng.gauss(0, 0.35)
    return base + slow + walk + noise


def build_series(rng, dev, start_ts, last_ts, now_hour):
    """Return report tuples for the device from 30 days ago through last_ts."""
    total_n = SAMPLES
    base, daily_amp, noise = dev["cpu"]
    mem_base, mem_amp, mem_drift = dev["mem"]
    disk_start, disk_end = dev["disk"]
    rows = []
    # Pre-roll smooth processes so the first displayed sample is not a cold start.
    s_cpu = rng.gauss(0, 1)
    s_mem = rng.gauss(0, 0.3)
    last_cpu = []
    last_mem = []
    for i in range(total_n):
        ts = start_ts + i * STEP
        if ts > last_ts:
            break
        s_cpu = 0.82 * s_cpu + rng.gauss(0, 1.05)
        s_mem = 0.9 * s_mem + rng.gauss(0, 0.22)
        frac = i / (total_n - 1)
        cpu = cpu_at(rng, i, base, daily_amp, noise, now_hour) + s_cpu * noise * 0.95
        cpu = round(clamp(cpu, 1.2, 97.0), 2)
        mem = mem_base + math.sin((ts % 86400) / 86400 * 2 * math.pi - 1.2) * mem_amp + mem_drift * math.sin(frac * math.pi * 2.4) + s_mem
        if dev["name"] == "pixel-8":
            # A couple of heavier app sessions per day.
            hour = ((ts % 86400) / 3600 + 1) % 24
            if 18 <= hour <= 21:
                mem += 2.8
                cpu = clamp(cpu + 4.5, 1.2, 97.0)
        if dev["name"] == "home-pi":
            hour = ((ts % 86400) / 3600 + 1) % 24
            if 20 <= hour <= 23:
                cpu = clamp(cpu + 2.6, 1.2, 97.0)
        mem = round(clamp(mem, 15.0, 94.0), 2)
        disk = round(clamp(disk_start + (disk_end - disk_start) * frac + rng.gauss(0, 0.018), 1.0, 99.0), 2)
        mem_used = int(dev["mem_total"] * mem / 100)
        disk_used = int(dev["disk_total"] * disk / 100)
        load1 = round(max(0.02, (cpu / 100.0) * dev["cores"] * dev["load_factor"] + rng.gauss(0, 0.035)), 2)
        uptime = max(90, dev["uptime"] - (last_ts - ts))
        top_cpu = [
            proc(name, pid, max(0.0, p_cpu * (0.45 + cpu / 70.0) + rng.gauss(0, 0.12)), p_mem * (0.92 + rng.random() * 0.1))
            for (name, pid, p_cpu, p_mem) in dev["top_cpu"]
        ]
        top_mem = [
            proc(name, pid, max(0.0, p_cpu * (0.4 + cpu / 75.0)), p_mem * (0.96 + rng.random() * 0.06))
            for (name, pid, p_cpu, p_mem) in dev["top_mem"]
        ]
        rows.append(
            (
                dev["id"],
                ts,
                cpu,
                mem,
                disk,
                mem_used,
                dev["mem_total"],
                disk_used,
                dev["disk_total"],
                load1,
                uptime,
                dev["cores"],
            )
        )
        last_cpu = top_cpu
        last_mem = top_mem
    return rows, last_cpu, last_mem


def main():
    if len(sys.argv) != 2:
        print("usage: seed_demo.py /path/to/vitals-demo.db", file=sys.stderr)
        return 2
    path = sys.argv[1]
    if os.path.exists(path):
        os.remove(path)
    for suffix in ("-wal", "-shm"):
        try:
            os.remove(path + suffix)
        except FileNotFoundError:
            pass
    os.makedirs(os.path.dirname(os.path.abspath(path)), exist_ok=True)

    con = sqlite3.connect(path)
    con.executescript(SCHEMA)
    con.execute("PRAGMA synchronous = OFF")
    con.execute("PRAGMA journal_mode = MEMORY")

    now = int(time.time())
    now -= now % STEP
    start_ts = now - (SAMPLES - 1) * STEP
    now_hour = (now % 86400) / 3600.0
    rng = random.Random(20261231)

    insert_sql = """
        INSERT INTO reports (device_id, ts, cpu, mem, disk, mem_used, mem_total, disk_used, disk_total, load1, uptime, cores)
        VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
    """
    total_rows = 0
    for dev in DEVICES:
        created_at = start_ts - 12 * 86400
        offline_for = dev.get("offline_for", 0)
        # Online devices end exactly at `now`; the offline Pi ended 47 minutes ago.
        last_ts = now - (offline_for // STEP) * STEP if offline_for else now
        rows, last_cpu, last_mem = build_series(rng, dev, start_ts, last_ts, now_hour)
        con.execute(
            """INSERT INTO devices (id, name, token_hash, created_at, last_seen, last_ip, hostname, os, kernel, arch, agent_version, interval_override)
               VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, NULL)""",
            (
                dev["id"],
                dev["name"],
                (dev["id"] * 4)[:64],
                created_at,
                last_ts,
                dev["last_ip"],
                dev["hostname"],
                dev["os"],
                dev["kernel"],
                dev["arch"],
                "0.1.0",
            ),
        )
        con.execute(
            "INSERT INTO device_processes (device_id, top_cpu, top_mem) VALUES (?, ?, ?)",
            (dev["id"], json.dumps(last_cpu, separators=(",", ":")), json.dumps(last_mem, separators=(",", ":"))),
        )
        for i in range(0, len(rows), 8000):
            con.executemany(insert_sql, rows[i : i + 8000])
        total_rows += len(rows)
        last = rows[-1]
        print(f"  {dev['name']:<10} {len(rows):>6} reports  cpu={last[2]:>5.1f}%  mem={last[3]:>5.1f}%  disk={last[4]:>5.1f}%  last_seen={fmt_age(now - last[1])}")

    con.commit()
    con.execute("PRAGMA optimize")
    con.close()
    print(f"Seeded {total_rows} reports into {path} ({os.path.getsize(path) / MIB:.1f} MiB)")
    return 0


def fmt_age(seconds):
    if seconds < 60:
        return f"{seconds}s ago"
    if seconds < 3600:
        return f"{seconds // 60}m ago"
    return f"{seconds // 3600}h ago"


if __name__ == "__main__":
    raise SystemExit(main())
