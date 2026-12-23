#!/bin/sh
# - - - - - - - - - - - - - - - - - - - - - - - - -
##@Version           :  202611271556-git
# @@Author           :  Jason Hempstead
# @@Contact          :  git-admin@casjaysdev.pro
# @@License          :  WTFPL
# @@ReadME            :  tests/image.sh -- docs/development.md
# @@Copyright         :  Copyright: (c) 2026 Jason Hempstead, Casjays Developments
# @@Created           :  Friday, November 27, 2026 15:38 EST
# @@File              :  image.sh
# @@Description       :  Validate the built runtime image and Tor health.
# @@Changelog         :  Add the required post-build OCI image check.
# @@TODO              :  None
# @@Other             :  Runs the image in an isolated disposable container.
# @@Resource          :  AI.md PART 26
# @@Terminal App      :  yes
# @@sudo/root         :  no
# @@Template          :  shell/bash
# - - - - - - - - - - - - - - - - - - - - - - - - -
# shellcheck disable=SC1001,SC1003,SC2001,SC2003,SC2016,SC2031,SC2090,SC2115,SC2120,SC2155,SC2199,SC2229,SC2317,SC2329
# - - - - - - - - - - - - - - - - - - - - - - - - -
set -eu

APPNAME="${0##*/}"
VERSION="202611271556-git"
RUN_USER="${USER:-$(id -un)}"
SET_UID="$(id -u)"
SCRIPT_SRC_DIR=$(CDPATH='' cd -- "$(dirname -- "$0")" && pwd)
export VERSION RUN_USER SET_UID
PROJECT_ROOT=$(cd -- "$SCRIPT_SRC_DIR/.." && pwd)
PROJECT_NAME=$(sed -n 's/^project_name:[[:space:]]*//p' "$PROJECT_ROOT/IDEA.md" | head -n1)
PROJECT_ORG=$(sed -n 's/^project_org:[[:space:]]*//p' "$PROJECT_ROOT/IDEA.md" | head -n1)
INTERNAL_NAME=$(sed -n 's/^internal_name:[[:space:]]*//p' "$PROJECT_ROOT/IDEA.md" | head -n1)
IMAGE=${IMAGE:-}
TOR_WAIT=${TOR_WAIT:-180}
REQUIRE_OVERLAY=${REQUIRE_OVERLAY:-0}
TEMP_DIR=
CONTAINER_NAME=

__cleanup() {
  if [ -n "$CONTAINER_NAME" ]; then
    docker exec --user 0 "$CONTAINER_NAME" chown -R "$SET_UID" /config /data >/dev/null 2>&1 || true
    docker rm -f "$CONTAINER_NAME" >/dev/null 2>&1 || true
  fi
  if [ -n "$TEMP_DIR" ] && [ -d "$TEMP_DIR" ]; then
    rm -rf -- "$TEMP_DIR"
  fi
}
trap __cleanup EXIT

if [ -z "$IMAGE" ] || [ -z "$PROJECT_NAME" ] || [ -z "$PROJECT_ORG" ]; then
  printf 'Usage: IMAGE=repository:tag %s\n' "$APPNAME" >&2
  exit 64
fi
if ! command -v docker >/dev/null 2>&1; then
  printf 'ERROR: docker is required for the runtime image check\n' >&2
  exit 69
fi
TMP_ROOT=${TMPDIR:-$HOME/.local/tmp}
PROJECT_TMP_DIR=${PROJECT_TMP_DIR:-$TMP_ROOT/$PROJECT_ORG/$INTERNAL_NAME}
mkdir -p "$PROJECT_TMP_DIR/runs"
TEMP_DIR=$(mktemp -d "$PROJECT_TMP_DIR/runs/${PROJECT_NAME}-XXXXXX")
chmod 700 "$TEMP_DIR"
mkdir -p "$TEMP_DIR/config" "$TEMP_DIR/data"
CONTAINER_NAME="$PROJECT_NAME-image-$(od -An -N4 -tx1 /dev/urandom | tr -d ' \n')"

docker run --rm -d --name "$CONTAINER_NAME" \
  -v "$TEMP_DIR/config:/config" -v "$TEMP_DIR/data:/data" "$IMAGE" >/dev/null

for binary in bash curl tor i2pd tini; do
  if ! docker exec "$CONTAINER_NAME" sh -c 'command -v "$1" >/dev/null 2>&1' sh "$binary"; then
    printf 'FAIL: runtime image is missing %s\n' "$binary" >&2
    exit 1
  fi
done

attempt=0
while [ "$attempt" -lt "$TOR_WAIT" ]; do
  health=$(docker exec "$CONTAINER_NAME" curl -q -sS --max-time 3 -H 'Accept: application/json' \
    http://127.0.0.1/api/v1/server/healthz 2>/dev/null || true)
  tor_status=$(printf '%s' "$health" | sed -n 's/.*"features":{"tor":{[^}]*"status":"\([^"]*\)".*/\1/p')
  if [ "$tor_status" = healthy ]; then
    printf 'PASS: runtime image Tor health is healthy\n'
    exit 0
  fi
  if [ "$tor_status" = error ]; then
    printf 'FAIL: runtime image Tor health reports error\n' >&2
    exit 1
  fi
  sleep 1
  attempt=$((attempt + 1))
done

if [ "$REQUIRE_OVERLAY" != 1 ] && { [ "$tor_status" = starting ] || [ "$tor_status" = unavailable ]; }; then
  if docker exec "$CONTAINER_NAME" curl -q -LSsf --max-time 8 https://example.com/ >/dev/null 2>&1; then
    printf 'FAIL: Tor remained %s despite outbound network access\n' "$tor_status" >&2
    exit 1
  fi
  printf 'SKIP: no outbound network (Tor status: %s)\n' "$tor_status" >&2
  exit 0
fi

printf 'FAIL: Tor health status %s after %s seconds\n' "${tor_status:-unavailable}" "$TOR_WAIT" >&2
exit 1

# ex: ts=2 sw=2 et filetype=sh
