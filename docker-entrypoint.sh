#!/bin/sh
# Start as root only long enough to make a mounted /data volume writable, then
# drop to the unprivileged "vitals" user. If the container is already running
# as a non-root user, it simply starts the hub as that user.
set -eu

DB_PATH="${VITALS_DB:-/data/vitals.db}"

if [ "$(id -u)" = "0" ]; then
  DATA_DIR="$(dirname "$DB_PATH")"
  mkdir -p "$DATA_DIR"
  chown -R vitals:vitals "$DATA_DIR" 2>/dev/null || true
  exec su-exec vitals:vitals /usr/local/bin/vitals "$@"
fi

exec /usr/local/bin/vitals "$@"
