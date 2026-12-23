#!/usr/bin/env bash

set -euo pipefail

SCRIPT_DIR=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
PROJECT_ROOT=$(git -C "$SCRIPT_DIR" rev-parse --show-toplevel)
project_variable() { sed -n "s/^$1:[[:space:]]*//p" "$PROJECT_ROOT/IDEA.md" | head -n1; }
PROJECT_NAME=$(project_variable project_name)
PROJECT_ORG=$(project_variable project_org)
INTERNAL_NAME=$(project_variable internal_name)
SERVER_BINARY=$(project_variable binary)
CLIENT_BINARY=$(project_variable client_binary)
if [[ -z "$PROJECT_NAME" || -z "$PROJECT_ORG" || -z "$INTERNAL_NAME" || -z "$SERVER_BINARY" || -z "$CLIENT_BINARY" ]]; then
  echo 'ERROR: required project and binary variables are missing from IDEA.md' >&2
  exit 78
fi
if ! command -v docker >/dev/null 2>&1; then
  echo 'ERROR: Docker is required to build test binaries' >&2
  exit 69
fi

TMP_ROOT=${TMPDIR:-$HOME/.local/tmp}
PROJECT_TMP_DIR=${PROJECT_TMP_DIR:-$TMP_ROOT/$PROJECT_ORG/$INTERNAL_NAME}
GO_CACHE=${GO_CACHE:-$PROJECT_TMP_DIR/go/mod}
GO_BUILD=${GO_BUILD:-$PROJECT_TMP_DIR/go/build}
BIN_DIR=$PROJECT_TMP_DIR/go/bin
mkdir -p "$BIN_DIR" "$GO_CACHE" "$GO_BUILD"

VERSION=${VERSION:-$(
  v=
  [ ! -s "$PROJECT_ROOT/release.txt" ] || v=$(tr -d '[:space:]' <"$PROJECT_ROOT/release.txt")
  if [ -n "$v" ]; then printf '%s' "$v"; else git -C "$PROJECT_ROOT" rev-parse --short=7 HEAD 2>/dev/null || printf devel; fi
)}
COMMIT_ID=$(git -C "$PROJECT_ROOT" rev-parse --short=7 HEAD 2>/dev/null || printf N/A)
BUILD_EPOCH=$(date -u +%s)
if [[ -f "$PROJECT_ROOT/site.txt" ]]; then OFFICIAL_SITE=$(head -n1 "$PROJECT_ROOT/site.txt"); else OFFICIAL_SITE=${OFFICIAL_SITE:-}; fi
BUILD_LDFLAGS="-X main.Version=$VERSION -X main.CommitID=$COMMIT_ID -X main.BuildEpoch=$BUILD_EPOCH -X main.OfficialSite=$OFFICIAL_SITE"
CONTAINER_NAME="$PROJECT_NAME-$(od -An -N4 -tx1 /dev/urandom | tr -d ' \n')"

# Container-side variable expansion is intentional; this script is passed to the Docker toolchain shell.
# shellcheck disable=SC2016
timeout -k 30 "${DOCKER_TIMEOUT:-3600}" docker run --rm --no-healthcheck \
  --name "$CONTAINER_NAME" --memory="${DOCKER_MEM:-8g}" --cpus="${DOCKER_CPUS:-2}" \
  --cpu-shares="${DOCKER_CPU_SHARES:-256}" \
  -v "$PROJECT_ROOT:/app" -v "$PROJECT_TMP_DIR:$PROJECT_TMP_DIR" \
  -v "$GO_CACHE:/usr/local/share/go/pkg/mod" -v "$GO_BUILD:/usr/local/share/go/cache" \
  -w /app -e PROJECT_TMP_DIR="$PROJECT_TMP_DIR" \
  -e SERVER_BINARY="$SERVER_BINARY" -e CLIENT_BINARY="$CLIENT_BINARY" \
  -e GOMODCACHE=/usr/local/share/go/pkg/mod -e GOCACHE=/usr/local/share/go/cache \
  -e CGO_ENABLED=0 -e GOFLAGS=-buildvcs=false -e BUILD_LDFLAGS="$BUILD_LDFLAGS" \
  casjaysdev/go:latest sh -ec '
    go mod download
    go build -buildvcs=false -gcflags "all=-N -l" -ldflags "$BUILD_LDFLAGS" -o "$PROJECT_TMP_DIR/go/bin/$SERVER_BINARY" ./src
    go build -buildvcs=false -gcflags "all=-N -l" -ldflags "$BUILD_LDFLAGS" -o "$PROJECT_TMP_DIR/go/bin/$CLIENT_BINARY" ./src/client
  '
