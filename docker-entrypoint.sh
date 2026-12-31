#!/bin/sh
# Keep the container unprivileged: this image runs as UID/GID 10001 (vitals).
# No root step, no chown. A host bind mount at /data must be writable by
# 10001:10001 (a named Docker volume inherits the right ownership).
set -eu

DB_PATH="${VITALS_DB:-/data/vitals.db}"
case "$DB_PATH" in
  /*) ;;
  *)
    echo "vitals: VITALS_DB must be an absolute path inside the container (got '$DB_PATH')" >&2
    exit 1
    ;;
esac
case "${DB_PATH%/}" in
  ""|/data)
    echo "vitals: VITALS_DB must point to a file below /data, not to the directory itself" >&2
    exit 1
    ;;
esac

exec /usr/local/bin/vitals "$@"
