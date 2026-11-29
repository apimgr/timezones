#!/usr/bin/env bash
# @@License : MIT

set -euo pipefail

APP_BIN=/usr/local/bin/timezones
APP_NAME=timezones

export TZ="${TZ:-America/New_York}"
export CONFIG_DIR="${CONFIG_DIR:-/config/${APP_NAME}}"
export DATA_DIR="${DATA_DIR:-/data/${APP_NAME}}"
export CACHE_DIR="${CACHE_DIR:-/data/${APP_NAME}/cache}"
export LOG_DIR="${LOG_DIR:-/data/log/${APP_NAME}}"
export DATABASE_DIR="${DATABASE_DIR:-/data/db/sqlite}"
export BACKUP_DIR="${BACKUP_DIR:-/data/backups/${APP_NAME}}"

if [[ ! -x "$APP_BIN" ]]; then
    printf 'ERROR: application binary is missing or not executable: %s\n' "$APP_BIN" >&2
    exit 127
fi

exec "$APP_BIN" "$@"
