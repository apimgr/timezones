#!/usr/bin/env bash
# @@License : MIT

set -eo pipefail

SCRIPT_DIR=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)

if ! command -v docker >/dev/null 2>&1; then
  echo "ERROR: docker not found: project test scripts build with Docker" >&2
  echo "Install Docker: https://docker.com/" >&2
  exit 69
fi

exec "$SCRIPT_DIR/docker.sh" "$@"
