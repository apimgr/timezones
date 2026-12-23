#!/usr/bin/env bash
# @@License : MIT

set -euo pipefail

SCRIPT_DIR=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
PROJECT_ROOT=$(git -C "$SCRIPT_DIR" rev-parse --show-toplevel)
__project_variable() { sed -n "s/^$1:[[:space:]]*//p" "$PROJECT_ROOT/IDEA.md" | sed -n '1p'; }
PROJECT_NAME=$(__project_variable project_name)
PROJECT_ORG=$(__project_variable project_org)
INTERNAL_NAME=$(__project_variable internal_name)
SERVER_BINARY=$(__project_variable binary)
CLIENT_BINARY=$(__project_variable client_binary)
if [[ -z "$PROJECT_NAME" || -z "$PROJECT_ORG" || -z "$INTERNAL_NAME" || -z "$SERVER_BINARY" || -z "$CLIENT_BINARY" ]]; then
  echo "ERROR: project_name, project_org, internal_name, binary, and client_binary must be defined in IDEA.md" >&2
  exit 78
fi
TMP_ROOT=${TMPDIR:-$HOME/.local/tmp}
PROJECT_TMP_DIR=${PROJECT_TMP_DIR:-$TMP_ROOT/$PROJECT_ORG/$INTERNAL_NAME}
TEMP_DIR=
NETWORK_NAME=
SERVER_NAME=
BROWSER_NAME=
TIMEOUT=${DOCKER_TIMEOUT:-1800}
E2E_SUBNET=${E2E_SUBNET:-}
__random_name() { printf '%s-%s' "$PROJECT_NAME" "$(od -An -N4 -tx1 /dev/urandom | tr -d ' \n')"; }

__cleanup() {
  local status=$?
  if [[ -n "$BROWSER_NAME" ]]; then docker rm -f "$BROWSER_NAME" >/dev/null 2>&1 || true; fi
  if [[ -n "$SERVER_NAME" ]]; then
    docker logs "$SERVER_NAME" >"$TEMP_DIR/server.log" 2>&1 || true
    if [[ "$status" -ne 0 ]]; then sed -E 's/(Operator token[^:]*: )[[:alnum:]_]+/\1[REDACTED]/g' "$TEMP_DIR/server.log" >&2 || true; fi
    docker rm -f "$SERVER_NAME" >/dev/null 2>&1 || true
  fi
  if [[ -n "$NETWORK_NAME" ]]; then docker network rm "$NETWORK_NAME" >/dev/null 2>&1 || true; fi
  if [[ -n "$TEMP_DIR" && -d "$TEMP_DIR" ]]; then rm -rf -- "$TEMP_DIR"; fi
}
trap __cleanup EXIT INT TERM

if ! command -v docker >/dev/null 2>&1; then
  echo 'ERROR: Docker is required for browser E2E testing' >&2
  exit 69
fi
mkdir -p "$PROJECT_TMP_DIR/runs"
TEMP_DIR=$(mktemp -d "$PROJECT_TMP_DIR/runs/${INTERNAL_NAME}-XXXXXX")
chmod 700 "$TEMP_DIR"
GO_CACHE=${GO_CACHE:-$PROJECT_TMP_DIR/go/mod}
GO_BUILD=${GO_BUILD:-$PROJECT_TMP_DIR/go/build}
BIN_DIR=$PROJECT_TMP_DIR/go/bin
mkdir -p "$GO_CACHE" "$GO_BUILD" "$BIN_DIR"
mkdir -p "$TEMP_DIR/runtime/config" "$TEMP_DIR/runtime/data" "$TEMP_DIR/runtime/logs" "$TEMP_DIR/runtime/backup" "$TEMP_DIR/suite/tests/e2e" "$TEMP_DIR/artifacts"
mkdir -p "$TEMP_DIR/runtime/config/server.d"
cat >"$TEMP_DIR/runtime/config/server.d/e2e.yml" <<'EOF'
server:
  ssl:
    enabled: true
    cert: /runtime/config/server.crt
    key: /runtime/config/server.key
  rate_limit:
    read:
      requests: 5000
    write:
      requests: 1000
    strict:
      requests: 1000
    auth_failures:
      requests: 1000
    global_burst: 10000
EOF
PORT=$(awk -v seed="$(od -An -N4 -tu4 /dev/urandom | tr -d ' ')" 'BEGIN { srand(seed); print 64000 + int(rand()*1000) }')
NETWORK_NAME=$(__random_name)
SERVER_NAME=$(__random_name)
BROWSER_NAME=$(__random_name)
RUNNER_NAME=$(__random_name)

docker run --rm --name "$(__random_name)" \
  -v "$TEMP_DIR/runtime/config:/certs" casjaysdev/go:latest \
  openssl req -x509 -newkey rsa:2048 -nodes -keyout /certs/server.key \
  -out /certs/server.crt -days 1 -subj /CN=timezones.test \
  -addext subjectAltName=DNS:timezones.test >/dev/null 2>&1

echo 'Building the server binary with the project Docker toolchain...'
"$SCRIPT_DIR/build_binaries.sh"
cp "$BIN_DIR/$SERVER_BINARY" "$TEMP_DIR/runtime/$SERVER_BINARY"
chmod 755 "$TEMP_DIR/runtime/$SERVER_BINARY"
cp "$PROJECT_ROOT/go.mod" "$PROJECT_ROOT/go.sum" "$TEMP_DIR/suite/"
cp "$PROJECT_ROOT/tests/e2e/"*_test.go "$TEMP_DIR/suite/tests/e2e/"
cp -R "$PROJECT_ROOT/tests/e2e/vendor" "$TEMP_DIR/suite/tests/e2e/"

echo 'Pulling isolated test images...'
docker pull alpine:latest
docker pull casjaysdev/go:latest
docker pull chromedp/headless-shell:latest

echo 'Preparing browser test modules in the Go container...'
timeout -k 30 "$TIMEOUT" docker run --rm --no-healthcheck \
  --name "$(__random_name)" --memory=2g --cpus=2 \
  -v "$TEMP_DIR/suite:/suite" -v "$GO_CACHE:/usr/local/share/go/pkg/mod" \
  -w /suite -e GOTOOLCHAIN=auto -e GOTELEMETRY=off \
  casjaysdev/go:latest go mod download

if [[ -n "$E2E_SUBNET" ]]; then
  docker network create --internal --subnet "$E2E_SUBNET" "$NETWORK_NAME" >/dev/null
else
  docker network create --internal "$NETWORK_NAME" >/dev/null
fi
docker run -d --name "$SERVER_NAME" --network "$NETWORK_NAME" \
  --network-alias timezone-server --network-alias timezones.test \
  -v "$TEMP_DIR/runtime:/runtime" alpine:latest \
  "/runtime/$SERVER_BINARY" --address 0.0.0.0 --port "$PORT" --config /runtime/config --data /runtime/data --log /runtime/logs --backup /runtime/backup --debug >/dev/null
SERVER_IP=$(docker inspect -f '{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}' "$SERVER_NAME")
docker run -d --name "$BROWSER_NAME" --network "$NETWORK_NAME" --network-alias headless-shell \
  --add-host="timezones.localhost:$SERVER_IP" \
  chromedp/headless-shell:latest \
  --remote-debugging-address=0.0.0.0 --remote-debugging-port=9223 --no-sandbox --disable-dev-shm-usage \
  --ignore-certificate-errors \
  --user-data-dir=/tmp/timezones-e2e \
  >/dev/null
BROWSER_IP=$(docker inspect -f '{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}' "$BROWSER_NAME")

echo 'Waiting for the application and browser sidecar...'
if ! timeout -k 5 75 docker run --rm --network "$NETWORK_NAME" --name "$(__random_name)" alpine:latest sh -c \
  "i=0
until wget --no-check-certificate -q -O /dev/null https://timezone-server:$PORT/server/healthz &&
  wget -q -O /dev/null http://$BROWSER_IP:9222/json/version; do
  i=\$((i+1))
  [ \$i -lt 60 ] || exit 1
  sleep 1
done"; then
  docker logs "$SERVER_NAME" >&2 || true
  docker logs "$BROWSER_NAME" >&2 || true
  echo 'ERROR: application or browser sidecar did not become ready' >&2
  exit 1
fi

echo 'Running Tier 1, Tier 2, and Tier 3 browser scenarios...'
E2E_TEST_ARGS=(-tags e2e -v ./tests/e2e/...)
if [[ -n "${TIMEZONES_E2E_TEST_FILTER:-}" ]]; then
  E2E_TEST_ARGS=(-tags e2e -run "$TIMEZONES_E2E_TEST_FILTER" -v ./tests/e2e/...)
fi
timeout -k 30 "$TIMEOUT" docker run --rm --no-healthcheck --name "$RUNNER_NAME" \
  --network "$NETWORK_NAME" --add-host="timezones.test:$SERVER_IP" --memory=2g --cpus=2 \
  -v "$TEMP_DIR/suite:/suite:ro" -v "$GO_CACHE:/usr/local/share/go/pkg/mod:ro" \
  -v "$TEMP_DIR/runtime/config:/test-config:ro" \
  -v "$TEMP_DIR/artifacts:/artifacts" \
  -v "$GO_BUILD:/usr/local/share/go/cache" -w /suite \
  -e E2E_BASE_URL="https://timezones.test:$PORT" \
  -e E2E_SERVER_IP="$SERVER_IP" -e E2E_SERVER_CERT_FILE=/test-config/server.crt \
  -e E2E_OPERATOR_SECRET_FILE=/test-config/secrets.yml \
  -e E2E_CDP_ENDPOINT="http://$BROWSER_IP:9222" \
  -e E2E_ARTIFACTS=/artifacts \
  -e GOCACHE=/usr/local/share/go/cache -e GOTOOLCHAIN=auto -e GOTELEMETRY=off \
  casjaysdev/go:latest go test -timeout 25m "${E2E_TEST_ARGS[@]}"
