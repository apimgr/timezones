#!/usr/bin/env bash
set -euo pipefail

# Check if incus is available
if ! command -v incus &>/dev/null; then
  echo "ERROR: incus not found. Install incus or use tests/docker.sh" >&2
  exit 69
fi

# Usage: tests/incus.sh [systemd|openrc|all]   (default: all)
# systemd runs in a Debian container, openrc in an Alpine container; each gets the full test run
MODE="${1:-all}"
case "$MODE" in
  systemd | openrc) MODES="$MODE" ;;
  all) MODES="systemd openrc" ;;
  *)
    echo "Usage: $0 [systemd|openrc|all]" >&2
    exit 2
    ;;
esac

# Detect the repository root and resolve project identifiers from IDEA.md.
SCRIPT_DIR=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
PROJECT_ROOT=$(git -C "$SCRIPT_DIR" rev-parse --show-toplevel)
cd "$PROJECT_ROOT"
project_variable() { sed -n "s/^$1:[[:space:]]*//p" IDEA.md | head -n 1; }
PROJECT_NAME=$(project_variable project_name)
PROJECT_ORG=$(project_variable project_org)
INTERNAL_NAME=${INTERNAL_NAME:-$(project_variable internal_name)}
INTERNAL_ORG=${INTERNAL_ORG:-$(project_variable internal_org)}
SERVER_BINARY=${SERVER_BINARY:-$(project_variable binary)}
CLIENT_BINARY=${CLIENT_BINARY:-$(project_variable client_binary)}
if [[ -z "$PROJECT_NAME" || -z "$PROJECT_ORG" || -z "$INTERNAL_NAME" || -z "$INTERNAL_ORG" || -z "$SERVER_BINARY" || -z "$CLIENT_BINARY" ]]; then
  echo 'ERROR: project_name, project_org, internal_name, internal_org, binary, and client_binary must be defined in IDEA.md' >&2
  exit 78
fi
CONTAINERS=()
TMP_ROOT=${TMPDIR:-$HOME/.local/tmp}
PROJECT_TMP_DIR=${PROJECT_TMP_DIR:-$TMP_ROOT/$PROJECT_ORG/$INTERNAL_NAME}
RUN_ID="${PROJECT_NAME}-test-$(date -u +%Y%m%dT%H%M%SZ)-$$"
RUN_DIR="$PROJECT_TMP_DIR/runs/$RUN_ID"
CONTAINER_PREFIX="${PROJECT_NAME}-$(od -An -N4 -tx1 /dev/urandom | tr -d ' \n')"

# Incus images, one per init system: systemd uses the latest Debian stable, OpenRC uses the
# latest stable Alpine release (update both when new stable releases ship)
INCUS_IMAGE_SYSTEMD="images:debian/trixie"
INCUS_IMAGE_OPENRC="images:alpine/${ALPINE_STABLE:-3.25}"

# Resource caps for every instance (the counterparts of DOCKER_CPUS and DOCKER_MEM); override from the environment
INCUS_CPUS="${INCUS_CPUS:-2}"
INCUS_MEM="${INCUS_MEM:-6GiB}"

# CPU priority for a container (0 lowest, 10 highest, the Incus default); only matters while CPU is contended
INCUS_CPU_PRIORITY="${INCUS_CPU_PRIORITY:-2}"

# Ceilings in seconds: one quick exec step, a package install, and the whole remote test run; override from the environment
INCUS_OP_TIMEOUT="${INCUS_OP_TIMEOUT:-60}"
INCUS_INSTALL_TIMEOUT="${INCUS_INSTALL_TIMEOUT:-900}"
INCUS_RUN_TIMEOUT="${INCUS_RUN_TIMEOUT:-3600}"

cleanup() {
  local c
  for c in "${CONTAINERS[@]}"; do incus delete "$c" --force 2>/dev/null || true; done
  if [[ -n "${RUN_DIR:-}" && -d "$RUN_DIR" ]]; then rm -r -- "$RUN_DIR"; fi
}
trap cleanup EXIT INT TERM

# Keep generated binaries and Go caches out of the repository.
BIN_DIR="$RUN_DIR/bin"
GO_CACHE=${GO_CACHE:-$PROJECT_TMP_DIR/go/mod}
GO_BUILD=${GO_BUILD:-$PROJECT_TMP_DIR/go/build}
mkdir -p "$RUN_DIR" "$BIN_DIR" "$GO_CACHE" "$GO_BUILD"
echo 'Building server and CLI with the project Docker toolchain...'
timeout -k 30 "${DOCKER_TIMEOUT:-3600}" docker run --rm --no-healthcheck \
  --name "${PROJECT_NAME}-$(od -An -N4 -tx1 /dev/urandom | tr -d ' \n')" \
  --memory=4g --cpus=2 --cpu-shares=256 \
  -v "$PROJECT_ROOT:/app:ro" -v "$PROJECT_TMP_DIR:/project-tmp" \
  -v "$GO_CACHE:/usr/local/share/go/pkg/mod" -v "$GO_BUILD:/usr/local/share/go/cache" \
  -w /app -e CGO_ENABLED=0 -e GOFLAGS=-buildvcs=false \
  -e GOMODCACHE=/usr/local/share/go/pkg/mod -e GOCACHE=/usr/local/share/go/cache \
  -e BIN_OUT="/project-tmp/runs/$RUN_ID/bin/$SERVER_BINARY" \
  -e CLI_OUT="/project-tmp/runs/$RUN_ID/bin/$CLIENT_BINARY" \
  casjaysdev/go:latest sh -ec "go mod download && go build -buildvcs=false -gcflags 'all=-N -l' -o \"\$BIN_OUT\" ./src && go build -buildvcs=false -gcflags 'all=-N -l' -o \"\$CLI_OUT\" ./src/client"

REMOTE_LIB=$(
  cat <<'REMOTE_LIB_EOF'
INTERNAL_NAME="${INTERNAL_NAME:-$PROJECT_NAME}"
INTERNAL_ORG="${INTERNAL_ORG:-$PROJECT_ORG}"
TEST_TEMP_DIR="/tmp/${INTERNAL_ORG}/${INTERNAL_NAME}/runs/${RUN_ID}"
__cleanup_remote() {
  if [[ -n "${TEST_TEMP_DIR:-}" && -d "$TEST_TEMP_DIR" ]]; then rm -r -- "$TEST_TEMP_DIR"; fi
}
trap __cleanup_remote EXIT INT TERM
umask 077
mkdir -p "$TEST_TEMP_DIR"
FAILURES=0
fail() { echo "✗ FAILED: $*" >&2; FAILURES=$((FAILURES + 1)); }
pass() { echo "✓ $*"; }
check() { local d="$1"; shift; if "$@" >/dev/null 2>&1; then pass "$d"; else fail "$d"; fi; }
check_not() { local d="$1"; shift; if "$@" >/dev/null 2>&1; then fail "$d"; else pass "$d"; fi; }
wait_for() { local n="$1" i; shift; for i in $(seq 1 "$n"); do "$@" >/dev/null 2>&1 && return 0; sleep 1; done; return 1; }

# A native service listens on the port the server saved in server.yml (a random 64xxx port; 80 is only the container default), so read it there
CONFIG_FILE="/etc/${INTERNAL_ORG}/${INTERNAL_NAME}/server.yml"
# server.port is read inside the server: section at ANY indentation; a dual port such as "8090,8443" yields its first number
port() { awk '/^server:/ {s=1; next} /^[^[:space:]#]/ {s=0} s && /^[[:space:]]+port:/ {v=$2; gsub(/[^0-9,]/, "", v); sub(/,.*/, "", v); print v; exit}' "$CONFIG_FILE" 2>/dev/null; }
api() { echo "http://localhost:$(port)/api/v1/server/healthz"; }
# The health helper asks for JSON: without an Accept header a curl client gets plain text and every jq check below would fail
healthz() { curl -q -LSsf --max-time 10 -H 'Accept: application/json' "$(api)"; }
healthz_data() { healthz | jq 'if has("data") then .data else . end'; }
healthz_up() { healthz_data | jq -e '.status' >/dev/null; }
overlay() { healthz_data | jq -r ".features.$1.$2"; }
check_accept() {
    local description="$1" accept="$2" expected="$3" url="$4" content_type
    content_type=$(curl -q -LSsf --max-time 10 -H "Accept: $accept" -o "$TEST_TEMP_DIR/response" -w '%{content_type}' "$url") || {
        fail "$description request"
        return
    }
    case "$content_type" in
        "$expected"*) pass "$description" ;;
        *) fail "$description (Content-Type: $content_type)" ;;
    esac
}

# One set of service helpers per init system; the test steps are identical for both
if [ "$INIT_MODE" = "systemd" ]; then
    UNIT_FILE="/etc/systemd/system/${INTERNAL_NAME}.service"
    svc_active()  { systemctl is-active --quiet "$INTERNAL_NAME"; }
    svc_enabled() { systemctl is-enabled --quiet "$INTERNAL_NAME"; }
    svc_pid()     { systemctl show -p MainPID --value "$INTERNAL_NAME"; }
else
    UNIT_FILE="/etc/init.d/${INTERNAL_NAME}"
    svc_active()  { rc-service "$INTERNAL_NAME" status 2>&1 | grep -q started; }
    svc_enabled() { rc-update show default | grep -qw "$INTERNAL_NAME"; }
    svc_pid()     { cat "/var/run/${INTERNAL_ORG}-${INTERNAL_NAME}.pid"; }
fi
svc_stopped() { ! svc_active; }
REMOTE_LIB_EOF
)

REMOTE_MAIN=$(
  cat <<'REMOTE_MAIN_EOF'
echo "=== [$INIT_MODE] Init system identity ==="
if [ "$INIT_MODE" = "systemd" ]; then
    check "PID 1 is systemd" test "$(cat /proc/1/comm)" = "systemd"
else
    check "OpenRC is running" test -d /run/openrc
    check "no systemd in this container" test ! -d /run/systemd/system
fi

echo "=== Version Check ==="
${SERVER_BINARY} --version

echo "=== Help Check ==="
${SERVER_BINARY} --help

echo "=== Binary Info ==="
ls -lh /usr/local/bin/${SERVER_BINARY}
file /usr/local/bin/${SERVER_BINARY}

echo "=== [$INIT_MODE] Service install (--service --install also enables and starts) ==="
${SERVER_BINARY} --service --install
check "service file installed at ${UNIT_FILE}" test -f "$UNIT_FILE"
if [ "$INIT_MODE" = "openrc" ]; then
    check "init script starts with #!/sbin/openrc-run" sh -c "head -1 '$UNIT_FILE' | grep '^#!/sbin/openrc-run' >/dev/null"
    check "init script is executable" test -x "$UNIT_FILE"
    check_not "init script is not a SysV script" grep -q 'BEGIN INIT INFO' "$UNIT_FILE"
fi
check "service enabled at boot" svc_enabled
check "service active after install" wait_for 30 svc_active
check "health endpoint answers after install" wait_for 60 healthz_up
check "service account exists" getent passwd "$INTERNAL_NAME"
check "server runs as the service account after the privilege drop" test "$(stat -c %U /proc/$(svc_pid))" = "$INTERNAL_NAME"

echo "=== [$INIT_MODE] Test-only debug endpoint and operator authentication ==="
OPERATOR_TOKEN=$(awk '/^server:/{in_server=1;next} /^[^[:space:]]/{in_server=0} in_server && /^  token:/{sub(/^  token:[[:space:]]*/, ""); gsub(/["\047]/, ""); print; exit}' "${CONF_ROOT:-/etc/${INTERNAL_ORG}/${INTERNAL_NAME}}/secrets.yml")
TEST_CONFIG_DIR="/etc/${INTERNAL_ORG}/${INTERNAL_NAME}/server.d"
mkdir -p "$TEST_CONFIG_DIR"
cat >"$TEST_CONFIG_DIR/90-incus-test.yml" <<'EOF'
server:
  tor:
    expose: true
  rate_limit:
    read:
      requests: 2000
    write:
      requests: 500
    health:
      requests: 2000
    strict:
      requests: 500
    global_burst: 5000
EOF
chown "${INTERNAL_NAME}:${INTERNAL_NAME}" "$TEST_CONFIG_DIR" "$TEST_CONFIG_DIR/90-incus-test.yml"
chmod 0700 "$TEST_CONFIG_DIR"
chmod 0600 "$TEST_CONFIG_DIR/90-incus-test.yml"
if [ "$INIT_MODE" = "systemd" ]; then
    mkdir -p "/etc/systemd/system/${INTERNAL_NAME}.service.d"
    cat >"/etc/systemd/system/${INTERNAL_NAME}.service.d/10-incus-test.conf" <<'EOF'
[Service]
Environment=DEBUG=true
EOF
    systemctl daemon-reload
else
    mkdir -p /etc/conf.d
    printf 'export DEBUG=true\n' >"/etc/conf.d/${INTERNAL_NAME}"
fi
${SERVER_BINARY} --service restart
check "debug test configuration restarted the service" wait_for 60 healthz_up
BASE_URL="http://127.0.0.1:$(port)"
DEBUG_URL="$BASE_URL/debug/vars"
status=$(curl -q -sS -o "$TEST_TEMP_DIR/operator-response" -w '%{http_code}' "$DEBUG_URL")
[ "$status" = 401 ] && pass "operator route rejects missing credentials" || fail "operator route rejects missing credentials (HTTP $status)"
status=$(curl -q -sS -o "$TEST_TEMP_DIR/operator-response" -w '%{http_code}' -H 'Authorization: Bearer invalid-token' "$DEBUG_URL")
[ "$status" = 401 ] && pass "operator route rejects invalid credentials" || fail "operator route rejects invalid credentials (HTTP $status)"
status=$(curl -q -sS -o "$TEST_TEMP_DIR/operator-response" -w '%{http_code}' "$DEBUG_URL?token=$OPERATOR_TOKEN")
[ "$status" = 401 ] && pass "operator route rejects query-string credentials" || fail "operator route rejects query-string credentials (HTTP $status)"
status=$(curl -q -sS -o "$TEST_TEMP_DIR/operator-response" -w '%{http_code}' -H 'Accept: application/json' -H "Authorization: Bearer $OPERATOR_TOKEN" "$DEBUG_URL")
if [ "$status" = 200 ] && jq -e 'type == "object"' "$TEST_TEMP_DIR/operator-response" >/dev/null && ! grep -F "$OPERATOR_TOKEN" "$TEST_TEMP_DIR/operator-response" >/dev/null; then
    pass "operator route accepts the server token and redacts credentials"
else
    fail "operator route accepts the server token and redacts credentials"
fi
status=$(curl -q -sS -o "$TEST_TEMP_DIR/owner-response" -w '%{http_code}' -H 'Accept: application/json' -X POST "$BASE_URL/api/v1/server/preferences/tokens/primary")
if [ "$status" = 201 ]; then
    OWNER_TOKEN=$(jq -r '.data.owner_token // empty' "$TEST_TEMP_DIR/owner-response")
else
    OWNER_TOKEN=
fi
if [ -n "$OWNER_TOKEN" ]; then
    status=$(curl -q -sS -o "$TEST_TEMP_DIR/linked-response" -w '%{http_code}' -H 'Accept: application/json' -H "Authorization: Bearer $OWNER_TOKEN" -H 'Content-Type: application/json' -d '{"name":"incus-test-linked"}' "$BASE_URL/api/v1/server/preferences/tokens")
    if [ "$status" = 201 ]; then
        LINKED_TOKEN=$(jq -r '.data.linked_token // empty' "$TEST_TEMP_DIR/linked-response")
    else
        LINKED_TOKEN=
    fi
else
    LINKED_TOKEN=
fi
if [ -n "$LINKED_TOKEN" ]; then
    status=$(curl -q -sS -o "$TEST_TEMP_DIR/owner-response" -w '%{http_code}' -H 'Accept: application/json' -H "Authorization: Bearer $LINKED_TOKEN" "$BASE_URL/api/v1/server/preferences/tokens")
    [ "$status" = 403 ] && pass "linked token cannot manage owner tokens" || fail "linked token cannot manage owner tokens (HTTP $status)"
else
    fail "primary token issues linked credentials"
fi

echo "=== [$INIT_MODE] Service restart ==="
OLD_PID=$(svc_pid)
${SERVER_BINARY} --service restart
check "service active after restart" wait_for 30 svc_active
check "health endpoint answers after restart" wait_for 60 healthz_up
check "restart replaced the process" test "$(svc_pid)" != "$OLD_PID"

echo "=== [$INIT_MODE] Service stop and start ==="
${SERVER_BINARY} --service stop
check "service stopped" wait_for 30 svc_stopped
check_not "health endpoint is down while stopped" curl -q -LSsf --max-time 3 "$(api)"
${SERVER_BINARY} --service start
check "service active after start" wait_for 30 svc_active
check "health endpoint answers after start" wait_for 60 healthz_up

echo "=== API Endpoint Tests ==="
# JSON response (default)
curl -q -LSsf http://localhost:$(port)/api/v1/server/healthz || fail "/api/v1/server/healthz"
# .txt extension (plain text)
curl -q -LSsf http://localhost:$(port)/api/v1/server/healthz.txt || fail "/api/v1/server/healthz.txt"
# Accept: application/json
curl -q -LSsf -H 'Accept: application/json' http://localhost:$(port)/server/healthz || fail "Accept JSON"
# Accept: text/plain
curl -q -LSsf -H 'Accept: text/plain' http://localhost:$(port)/server/healthz || fail "Accept text/plain"

echo "=== Project-Specific Timezone Endpoint Tests ==="
BASE_URL="http://localhost:$(port)"
API_URL="${BASE_URL}/api/v1"
check_url() { local label="$1" url="$2"; if curl -q -LSsf --max-time 10 "$url" >/dev/null; then pass "$label"; else fail "$label"; fi; }
check_url "timezone list API" "$API_URL/timezones"
check_url "raw timezone dataset API" "$API_URL/timezones.json"
check_url "timezone search API" "$API_URL/timezones/search?q=America%2FNew_York"
check_url "timezone offset API" "$API_URL/timezones/offset/-5"
check_url "timezone abbreviation API" "$API_URL/timezones/abbr/EST"
check_url "timezone IANA lookup API" "$API_URL/timezones/utc/America/New_York"
check_url "timezone display-name lookup API" "$API_URL/timezones/value/Eastern%20Standard%20Time"
check_url "random timezone API" "$API_URL/timezones/random"
check_url "current-time API" "$API_URL/timezones/current/America/New_York"
check_url "statistics API" "$API_URL/stats"
check_url "count API" "$API_URL/count"
check_url "API root" "$API_URL/"
check_url "text timezone list" "$API_URL/timezones.txt"
check_url "text timezone search" "$API_URL/timezones/search.txt?q=America%2FNew_York"
check_url "text random timezone" "$API_URL/timezones/random.txt"
check_url "text statistics" "$API_URL/stats.txt"
check_url "text count" "$API_URL/count.txt"
check_url "home page" "$BASE_URL/"
check_url "timezone list page" "$BASE_URL/timezones"
check_url "timezone search page" "$BASE_URL/timezones/search?q=America%2FNew_York"
check_url "random timezone page" "$BASE_URL/timezones/random"
check_url "offset filter page" "$BASE_URL/timezones/offset/-5"
check_url "abbreviation filter page" "$BASE_URL/timezones/abbr/EST"
check_url "IANA timezone page" "$BASE_URL/timezones/utc/America/New_York"
check_url "display-name page" "$BASE_URL/timezones/value/Eastern%20Standard%20Time"
check_url "current-time page" "$BASE_URL/timezones/current/America/New_York"
check_url "statistics page" "$BASE_URL/stats"
check_url "count page" "$BASE_URL/count"
check_url "about page" "$BASE_URL/server/about"
check_url "help page" "$BASE_URL/server/help"
check_url "privacy page" "$BASE_URL/server/privacy"
check_url "terms page" "$BASE_URL/server/terms"
check_url "health page" "$BASE_URL/server/healthz"
check_url "OpenAPI page" "$BASE_URL/server/docs/swagger"
check_url "GraphQL explorer" "$BASE_URL/server/docs/graphql"
check_url "OpenAPI JSON" "$API_URL/server/swagger"
check "GraphQL query" sh -c "curl -q -LSsf --max-time 10 -H 'Accept: application/json' -H 'Content-Type: application/json' -d '{\"query\":\"{ timezones { value } }\"}' '$API_URL/server/graphql' | jq -e . >/dev/null"
check "GraphQL GET query" sh -c "curl -q -G -LSsf --max-time 10 -H 'Accept: application/json' --data-urlencode 'query={ timezones { value } }' '$API_URL/server/graphql' | jq -e . >/dev/null"
check "GraphQL GET alias" sh -c "curl -q -G -LSsf --max-time 10 -H 'Accept: application/json' --data-urlencode 'query={ timezones { value } }' '$BASE_URL/api/graphql' | jq -e . >/dev/null"

for route in \
    /api/v1/ /api/v1/server/about /api/v1/server/help /api/v1/server/privacy \
    /api/v1/server/terms /api/v1/server/healthz /api/v1/timezones \
    /api/v1/timezones.json '/api/v1/timezones/search?q=America%2FNew_York' \
    /api/v1/timezones/offset/-5 /api/v1/timezones/abbr/EST \
    /api/v1/timezones/utc/America/New_York \
    '/api/v1/timezones/value/Eastern%20Standard%20Time' \
    /api/v1/timezones/random /api/v1/timezones/current/America/New_York \
    /api/v1/stats /api/v1/count; do
    check_accept "JSON negotiation $route" application/json application/json "$BASE_URL$route"
    check_accept "plain-text negotiation $route" text/plain text/plain "$BASE_URL$route"
done

for route in \
    / /timezones '/timezones/search?q=America%2FNew_York' /timezones/random \
    /timezones/offset/-5 /timezones/abbr/EST /timezones/utc/America/New_York \
    '/timezones/value/Eastern%20Standard%20Time' /timezones/current/America/New_York \
    /stats /count /server/about /server/help /server/healthz /server/privacy \
    /server/terms /server/docs/swagger /server/docs/graphql; do
    check_accept "HTML negotiation $route" text/html text/html "$BASE_URL$route"
    check_accept "plain-text negotiation $route" text/plain text/plain "$BASE_URL$route"
done

echo "=== Open API Smoke Test ==="
# No token needed for the public endpoints; MCP, metrics and token routes are checked separately (a missing token answers 401)
if curl -q -LSsf -H 'Accept: application/json' "http://localhost:$(port)/server/healthz" | jq -e 'if has("data") then .data.status else .status end' >/dev/null; then pass "Health endpoint works"; else fail "Health endpoint"; fi

echo "=== Binary Rename Tests ==="
# Binaries show the ACTUAL name in --help/--version (not hardcoded)
cp /usr/local/bin/${SERVER_BINARY} "$TEST_TEMP_DIR/renamed-server"
chmod +x "$TEST_TEMP_DIR/renamed-server"
if "$TEST_TEMP_DIR/renamed-server" --help 2>&1 | grep 'renamed-server' >/dev/null; then pass "Server binary rename works (--help shows actual name)"; else fail "Server --help does not show renamed binary name"; fi

echo "=== Companion Client Tests ==="
if [ -x "/usr/local/bin/${CLIENT_BINARY}" ]; then
    ${CLIENT_BINARY} --version || fail "CLI --version"
    ${CLIENT_BINARY} --help || fail "CLI --help"

    cp /usr/local/bin/${CLIENT_BINARY} "$TEST_TEMP_DIR/renamed-cli"
    chmod +x "$TEST_TEMP_DIR/renamed-cli"
    if "$TEST_TEMP_DIR/renamed-cli" --help 2>&1 | grep 'renamed-cli' >/dev/null; then pass "CLI binary rename works"; else fail "CLI --help does not show renamed binary name"; fi

    echo '--- CLI Full Functionality Tests ---'
    umask 077
    export XDG_CONFIG_HOME="$TEST_TEMP_DIR/xdg-config" XDG_CACHE_HOME="$TEST_TEMP_DIR/xdg-cache"
    if [ -n "$LINKED_TOKEN" ] && ${CLIENT_BINARY} --server "$BASE_URL" --token "$LINKED_TOKEN" --output json --color no get America/New_York >"$TEST_TEMP_DIR/cli-get.json" 2>"$TEST_TEMP_DIR/cli-get.err"; then
        jq -e '.value == "Eastern Standard Time"' "$TEST_TEMP_DIR/cli-get.json" >/dev/null && pass "CLI reads a timezone with a linked token" || fail "CLI timezone lookup output"
    else
        fail "CLI reads a timezone with a linked token"
    fi
    if [ -n "$OWNER_TOKEN" ] && ${CLIENT_BINARY} --server "$BASE_URL" --token "$OWNER_TOKEN" --output json --color no token create --name incus-cli-test >"$TEST_TEMP_DIR/cli-token-create.json" 2>"$TEST_TEMP_DIR/cli-token-create.err"; then
        CLI_TOKEN_ID=$(jq -r '.id // empty' "$TEST_TEMP_DIR/cli-token-create.json")
        if [ -n "$CLI_TOKEN_ID" ] && ${CLIENT_BINARY} --server "$BASE_URL" --token "$OWNER_TOKEN" --output json --color no token rename "$CLI_TOKEN_ID" incus-cli-renamed >"$TEST_TEMP_DIR/cli-token-rename.json" 2>"$TEST_TEMP_DIR/cli-token-rename.err"; then
            ${CLIENT_BINARY} --server "$BASE_URL" --token "$OWNER_TOKEN" --output json --color no token list >"$TEST_TEMP_DIR/cli-token-list.json" 2>"$TEST_TEMP_DIR/cli-token-list.err" && jq -e --arg id "$CLI_TOKEN_ID" '.linked[] | select(.id == $id and .name == "incus-cli-renamed")' "$TEST_TEMP_DIR/cli-token-list.json" >/dev/null && pass "CLI creates, renames, and lists linked tokens" || fail "CLI creates, renames, and lists linked tokens"
            ${CLIENT_BINARY} --server "$BASE_URL" --token "$OWNER_TOKEN" --output json --color no token revoke "$CLI_TOKEN_ID" >"$TEST_TEMP_DIR/cli-token-revoke.json" 2>"$TEST_TEMP_DIR/cli-token-revoke.err" && pass "CLI revokes linked tokens" || fail "CLI revokes linked tokens"
        else
            fail "CLI creates and renames linked tokens"
        fi
    else
        fail "CLI creates linked tokens with the primary credential"
    fi
    if ${CLIENT_BINARY} --server "$BASE_URL" --token invalid-owner-token --output json --color no token list >"$TEST_TEMP_DIR/cli-invalid.out" 2>"$TEST_TEMP_DIR/cli-invalid.err"; then
        fail "CLI rejects an invalid bearer token"
    elif grep -qi 'unauthorized\|invalid\|token\|credential' "$TEST_TEMP_DIR/cli-invalid.err"; then
        pass "CLI reports invalid bearer credentials"
    else
        fail "CLI reports a clear invalid-credential error"
    fi
else
    fail "companion client is installed at /usr/local/bin/${CLIENT_BINARY}"
fi

echo "=== Agent Tests (if exists) ==="

echo "=== [$INIT_MODE] Tor hidden service (tor is installed in this container) ==="
DATA_ROOT="/var/lib/${INTERNAL_ORG}/${INTERNAL_NAME}"
CONF_ROOT="/etc/${INTERNAL_ORG}/${INTERNAL_NAME}"
check "tor binary is installed" command -v tor
check "features.tor.enabled is true" test "$(overlay tor enabled)" = "true"
case "$(overlay tor status)" in
    disabled|starting|healthy|unavailable) pass "features.tor.status is one of the four contract words" ;;
    *) fail "features.tor.status is not one of the four contract words" ;;
esac
# Bootstrap needs outbound network. REQUIRE_OVERLAY=1 makes a missing network a failure instead of a SKIP.
for _ in $(seq 1 "${TOR_WAIT:-300}"); do [ "$(overlay tor status)" = "healthy" ] && break; sleep 1; done
if [ "$(overlay tor status)" = "healthy" ]; then
    if [[ "$(overlay tor hostname)" =~ ^[a-z2-7]{56}\.onion$ ]]; then pass "tor hostname is a v3 onion address"; else fail "tor hostname is not a v3 onion address"; fi
    check "features.tor.running is true" test "$(overlay tor running)" = "true"
    check "checks.tor is ok" test "$(healthz_data | jq -r '.checks.tor')" = "ok"
    check "onion hostname file persisted" test -s "${DATA_ROOT}/tor/site/hostname"
    for d in "${CONF_ROOT}/tor" "${DATA_ROOT}/tor" "${DATA_ROOT}/tor/site"; do
        check "$d is mode 700" test "$(stat -c %a "$d")" = "700"
    done
elif [ "${REQUIRE_OVERLAY:-0}" = "1" ]; then
    fail "Tor did not become healthy within ${TOR_WAIT:-300}s"
else
    echo "SKIP: Tor did not bootstrap within ${TOR_WAIT:-300}s (no outbound network?). The contract is still checked." >&2
    case "$(overlay tor status)" in
        starting) check "starting maps to checks.tor ok" test "$(healthz_data | jq -r '.checks.tor')" = "ok" ;;
        unavailable) check "unavailable maps to checks.tor degraded" test "$(healthz_data | jq -r '.checks.tor')" = "degraded" ;;
        *) fail "Tor is neither starting nor unavailable while not healthy" ;;
    esac
fi
if healthz_data | grep -Eq '/(etc|var|home|config|data)/'; then fail "health response leaks a filesystem path"; else pass "health response carries no filesystem path"; fi

echo "=== [$INIT_MODE] Tor missing binary (must be disabled, never an error) ==="
TOR_COMMAND=$(command -v tor)
TOR_TARGET=$(readlink -f "$TOR_COMMAND")
mv "$TOR_COMMAND" "${TOR_COMMAND}.hidden"
if [ "$TOR_TARGET" != "$TOR_COMMAND" ] && [ -e "$TOR_TARGET" ]; then mv "$TOR_TARGET" "${TOR_TARGET}.hidden"; fi
${SERVER_BINARY} --service restart
wait_for 60 healthz_up
check "enabled is false without the binary" test "$(overlay tor enabled)" = "false"
check "running is false" test "$(overlay tor running)" = "false"
check "status is disabled" test "$(overlay tor status)" = "disabled"
check "hostname is empty" test -z "$(overlay tor hostname)"
check "checks.tor is omitted" test "$(healthz_data | jq '(.checks | has("tor"))')" = "false"
if [ "$TOR_TARGET" != "$TOR_COMMAND" ] && [ -e "${TOR_TARGET}.hidden" ]; then mv "${TOR_TARGET}.hidden" "$TOR_TARGET"; fi
mv "${TOR_COMMAND}.hidden" "$TOR_COMMAND"
${SERVER_BINARY} --service restart
wait_for 60 healthz_up

echo "=== [$INIT_MODE] I2P (off by default in a system container, i2pd is installed) ==="
check "i2pd binary is installed" command -v i2pd
check "server.yml is 0600 after start" test "$(stat -c %a "${CONF_ROOT}/server.yml")" = "600"
check "features.i2p.enabled is false by default in a system container" test "$(overlay i2p enabled)" = "false"
check "status is disabled by default" test "$(overlay i2p status)" = "disabled"
check "checks.i2p is omitted by default" test "$(healthz_data | jq '(.checks | has("i2p"))')" = "false"

echo "=== [$INIT_MODE] I2P enabled by a drop-in (opt-in, i2pd is installed) ==="
mkdir -p "${CONF_ROOT}/server.d"
printf 'server:\n  i2p:\n    enabled: true\n    expose: true\n' > "${CONF_ROOT}/server.d/50-i2p.yml"
chown "${INTERNAL_NAME}:${INTERNAL_NAME}" "${CONF_ROOT}/server.d" "${CONF_ROOT}/server.d/50-i2p.yml"
chmod 0700 "${CONF_ROOT}/server.d"
chmod 0600 "${CONF_ROOT}/server.d/50-i2p.yml"
${SERVER_BINARY} --service restart
wait_for 60 healthz_up
check "features.i2p.enabled is true after opting in" test "$(overlay i2p enabled)" = "true"
check "features.i2p.provider is i2pd" test "$(overlay i2p provider)" = "i2pd"
case "$(overlay i2p status)" in
    starting|healthy|unavailable) pass "features.i2p.status is a contract word for an enabled network" ;;
    *) fail "features.i2p.status is not valid for an enabled network" ;;
esac
for _ in $(seq 1 "${I2P_WAIT:-600}"); do [ "$(overlay i2p status)" = "healthy" ] && break; sleep 1; done
if [ "$(overlay i2p status)" = "healthy" ]; then
    if [[ "$(overlay i2p hostname)" =~ ^[a-z2-7]{52}\.b32\.i2p$ ]]; then pass "i2p hostname is a .b32.i2p address"; else fail "i2p hostname is not a .b32.i2p address"; fi
    check "features.i2p.running is true" test "$(overlay i2p running)" = "true"
    check "checks.i2p is ok" test "$(healthz_data | jq -r '.checks.i2p')" = "ok"
    check "destination key persisted" sh -c "find '${DATA_ROOT}/i2p/site' -type f -size +0 | grep . >/dev/null"
elif [ "${REQUIRE_OVERLAY:-0}" = "1" ]; then
    fail "I2P did not become healthy within ${I2P_WAIT:-600}s"
else
    echo "SKIP: I2P did not build tunnels within ${I2P_WAIT:-600}s (no outbound network?). The contract is still checked." >&2
fi
if healthz_data | grep -Eq '/(etc|var|home|config|data)/'; then fail "health response leaks a filesystem path"; else pass "health response carries no filesystem path"; fi

echo "=== [$INIT_MODE] I2P missing provider (enabled by the drop-in, no i2pd: disabled, never an error) ==="
I2PD_COMMAND=$(command -v i2pd)
I2PD_TARGET=$(readlink -f "$I2PD_COMMAND")
mv "$I2PD_COMMAND" "${I2PD_COMMAND}.hidden"
if [ "$I2PD_TARGET" != "$I2PD_COMMAND" ] && [ -e "$I2PD_TARGET" ]; then mv "$I2PD_TARGET" "${I2PD_TARGET}.hidden"; fi
${SERVER_BINARY} --service restart
wait_for 60 healthz_up
check "enabled is false without a provider" test "$(overlay i2p enabled)" = "false"
check "status is disabled" test "$(overlay i2p status)" = "disabled"
check "provider is none" test "$(overlay i2p provider)" = "none"
check "checks.i2p is omitted" test "$(healthz_data | jq '(.checks | has("i2p"))')" = "false"
if [ "$I2PD_TARGET" != "$I2PD_COMMAND" ] && [ -e "${I2PD_TARGET}.hidden" ]; then mv "${I2PD_TARGET}.hidden" "$I2PD_TARGET"; fi
mv "${I2PD_COMMAND}.hidden" "$I2PD_COMMAND"
rm -f "${CONF_ROOT}/server.d/50-i2p.yml"
${SERVER_BINARY} --service restart
wait_for 60 healthz_up

[ "$FAILURES" -eq 0 ] || { echo "$FAILURES check(s) failed" >&2; exit 1; }
echo "=== [$INIT_MODE] Main tests passed ==="
REMOTE_MAIN_EOF
)

REMOTE_AFTER=$(
  cat <<'REMOTE_AFTER_EOF'
echo "=== [$INIT_MODE] Boot persistence (container was restarted) ==="
check "service still enabled after reboot" svc_enabled
check "service came back after reboot" wait_for 120 svc_active
check "health endpoint answers after reboot" wait_for 120 healthz_up

echo "=== [$INIT_MODE] Service disable (keeps the service file) ==="
${SERVER_BINARY} --service --disable
check_not "service not enabled after --disable" svc_enabled
check "service not active after --disable" wait_for 30 svc_stopped
check "service file kept after --disable" test -f "$UNIT_FILE"

echo "=== [$INIT_MODE] Service re-install ==="
${SERVER_BINARY} --service --install
check "service enabled again" svc_enabled
check "service active again" wait_for 30 svc_active
check "health endpoint answers again" wait_for 60 healthz_up

echo "=== [$INIT_MODE] Service uninstall (confirmation prompt answered with y) ==="
printf 'y\n' | ${SERVER_BINARY} --service --uninstall
check_not "service file removed" test -e "$UNIT_FILE"
check_not "service not enabled" svc_enabled
check "service not active" wait_for 30 svc_stopped
check_not "data directory removed" test -d "/var/lib/${INTERNAL_ORG}/${INTERNAL_NAME}"

[ "$FAILURES" -eq 0 ] || { echo "$FAILURES check(s) failed" >&2; exit 1; }
echo "=== [$INIT_MODE] All tests passed ==="
REMOTE_AFTER_EOF
)

# Every exec step has a ceiling: iexec SECONDS CONTAINER COMMAND...
iexec() {
  local secs="$1" container="$2"
  shift 2
  timeout "$secs" incus exec "$container" -- "$@"
}

# Run a script inside the container with the init mode and project names
# Every script fragment is its own argument: printf puts a newline after each one, because $(cat <<EOF) strips the trailing newline of a heredoc
remote() {
  local container="$1" init="$2"
  shift 2
  printf '%s\n' "$@" | timeout "$INCUS_RUN_TIMEOUT" incus exec "$container" -- env INIT_MODE="$init" PROJECT_NAME="$PROJECT_NAME" PROJECT_ORG="$PROJECT_ORG" SERVER_BINARY="$SERVER_BINARY" CLIENT_BINARY="$CLIENT_BINARY" \
    RUN_ID="$RUN_ID" \
    INTERNAL_NAME="$INTERNAL_NAME" INTERNAL_ORG="$INTERNAL_ORG" REQUIRE_OVERLAY="${REQUIRE_OVERLAY:-0}" \
    TOR_WAIT="${TOR_WAIT:-300}" I2P_WAIT="${I2P_WAIT:-600}" bash -s
}

# Wait until the container accepts commands, its init system finished booting and the network is up
wait_boot() {
  local container="$1" init="$2" state
  for _ in $(seq 1 60); do
    iexec "$INCUS_OP_TIMEOUT" "$container" true 2>/dev/null && break
    sleep 1
  done
  if [ "$init" = "systemd" ]; then
    # "degraded" is normal in a container; only "starting" means boot is unfinished
    for _ in $(seq 1 90); do
      state=$(iexec "$INCUS_OP_TIMEOUT" "$container" systemctl is-system-running 2>/dev/null || true)
      [ -n "$state" ] && [ "$state" != "starting" ] && break
      sleep 1
    done
  else
    for _ in $(seq 1 60); do
      iexec "$INCUS_OP_TIMEOUT" "$container" test -d /run/openrc 2>/dev/null && break
      sleep 1
    done
  fi
  for _ in $(seq 1 60); do
    iexec "$INCUS_OP_TIMEOUT" "$container" sh -c 'ip route | grep "^default" >/dev/null' 2>/dev/null && break
    sleep 1
  done
}

run_mode() {
  local init="$1" image container
  if [ "$init" = "systemd" ]; then image="$INCUS_IMAGE_SYSTEMD"; else image="$INCUS_IMAGE_OPENRC"; fi
  container="${CONTAINER_PREFIX}-${init}"
  CONTAINERS+=("$container")

  echo "=== [$init] Launching Incus container ($image) ==="
  incus launch "$image" "$container" -c limits.cpu="$INCUS_CPUS" -c limits.memory="$INCUS_MEM" -c limits.cpu.priority="$INCUS_CPU_PRIORITY"
  wait_boot "$container" "$init"

  echo "=== [$init] Installing test tools, tor and i2pd ==="
  if [ "$init" = "systemd" ]; then
    iexec "$INCUS_INSTALL_TIMEOUT" "$container" bash -c 'apt-get update -qq && DEBIAN_FRONTEND=noninteractive apt-get install -y -qq curl jq file tor i2pd' >/dev/null
    # The distro tor/i2pd services are NOT what is tested: the server runs its own dedicated, isolated instances (PART 31)
    iexec "$INCUS_OP_TIMEOUT" "$container" systemctl disable --now tor.service tor@default.service i2pd.service 2>/dev/null || true
  else
    iexec "$INCUS_INSTALL_TIMEOUT" "$container" sh -c 'apk add --no-cache bash curl jq file tor i2pd tzdata ca-certificates' >/dev/null
    iexec "$INCUS_OP_TIMEOUT" "$container" sh -c 'rc-service tor stop; rc-service i2pd stop; rc-update del tor; rc-update del i2pd' 2>/dev/null || true
  fi

  echo "=== [$init] Copying binaries to container ==="
  incus file push "${BIN_DIR}/${SERVER_BINARY}" "$container/usr/local/bin/"
  iexec "$INCUS_OP_TIMEOUT" "$container" chmod +x "/usr/local/bin/${SERVER_BINARY}"
  incus file push "${BIN_DIR}/${CLIENT_BINARY}" "$container/usr/local/bin/"
  iexec "$INCUS_OP_TIMEOUT" "$container" chmod +x "/usr/local/bin/${CLIENT_BINARY}"

  echo "=== [$init] Running tests in Incus ==="
  remote "$container" "$init" "$REMOTE_LIB" "$REMOTE_MAIN"

  echo "=== [$init] Restarting the container (boot persistence) ==="
  timeout "$INCUS_OP_TIMEOUT" incus restart "$container"
  wait_boot "$container" "$init"
  remote "$container" "$init" "$REMOTE_LIB" "$REMOTE_AFTER"
  incus delete "$container" --force
}

# One container per init system, run one after the other (never in parallel)
run_mode_list() {
  local init
  for init in $MODES; do
    run_mode "$init"
  done
}
run_mode_list

echo "Incus tests completed successfully ($MODES)"
