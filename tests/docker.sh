#!/usr/bin/env bash
# @@License : MIT

set -eo pipefail

SCRIPT_DIR=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
PROJECT_ROOT=$(git -C "$SCRIPT_DIR" rev-parse --show-toplevel)
project_variable() { sed -n "s/^$1:[[:space:]]*//p" "$PROJECT_ROOT/IDEA.md" | head -n1; }
PROJECT_NAME=$(project_variable project_name)
PROJECT_ORG=$(project_variable project_org)
INTERNAL_NAME=$(project_variable internal_name)
SERVER_BINARY=$(project_variable binary)
CLIENT_BINARY=$(project_variable client_binary)
if [[ -z "$PROJECT_NAME" || -z "$PROJECT_ORG" || -z "$INTERNAL_NAME" || -z "$SERVER_BINARY" || -z "$CLIENT_BINARY" ]]; then
  echo "ERROR: project_name, project_org, internal_name, binary, and client_binary must be defined in IDEA.md" >&2
  exit 78
fi
TEMP_ROOT=${TMPDIR:-/tmp}/$PROJECT_ORG
TEMP_DIR=
CONTAINER_NAME=

cleanup() {
  if [[ -n "$CONTAINER_NAME" ]]; then
    docker rm -f "$CONTAINER_NAME" >/dev/null 2>&1 || true
  fi
  if [[ -n "$TEMP_DIR" && -d "$TEMP_DIR" ]]; then rm -rf -- "$TEMP_DIR"; fi
}

trap cleanup EXIT INT TERM

if ! command -v docker >/dev/null 2>&1; then
  echo "ERROR: docker not found: this test requires Docker" >&2
  exit 69
fi

mkdir -p "$TEMP_ROOT"
TEMP_DIR=$(mktemp -d "$TEMP_ROOT/${INTERNAL_NAME}-XXXXXX")
chmod 700 "$TEMP_DIR"
GO_CACHE=${GO_CACHE:-$TEMP_DIR/go/pkg/mod}
GO_BUILD=${GO_BUILD:-$TEMP_DIR/go/build}
BIN_DIR=${BINDIR:-$TEMP_DIR/binaries}
RELEASE_DIR=$TEMP_DIR/releases
TOR_WAIT=${TOR_WAIT:-300}
I2P_WAIT=${I2P_WAIT:-600}
REQUIRE_OVERLAY=${REQUIRE_OVERLAY:-0}
mkdir -p "$GO_CACHE" "$GO_BUILD"
mkdir -p "$BIN_DIR"
mkdir -p "$TEMP_DIR/config" "$TEMP_DIR/data" "$TEMP_DIR/logs"

if [[ -x "$BIN_DIR/$SERVER_BINARY" && -x "$BIN_DIR/$CLIENT_BINARY" ]]; then
  echo "Using supplied server and CLI binaries from $BIN_DIR..."
else
  echo "Building server and CLI in the Go Docker toolchain..."
  make -C "$PROJECT_ROOT" build BINDIR="$BIN_DIR" RELDIR="$RELEASE_DIR" GO_CACHE="$GO_CACHE" GO_BUILD="$GO_BUILD"
fi

CONTAINER_NAME="$PROJECT_NAME-$(od -An -N4 -tx1 /dev/urandom | tr -d ' \n')"
echo "Running binary checks in isolated Alpine container $CONTAINER_NAME..."
docker run --rm -i --name "$CONTAINER_NAME" -e SERVER_BINARY="$SERVER_BINARY" -e CLIENT_BINARY="$CLIENT_BINARY" -e INTERNAL_NAME="$INTERNAL_NAME" -e TOR_WAIT="$TOR_WAIT" -e I2P_WAIT="$I2P_WAIT" -e REQUIRE_OVERLAY="$REQUIRE_OVERLAY" -v "$BIN_DIR:/app:ro" -v "$TEMP_DIR:/test" alpine:latest sh -s <<'ALPINE_TEST'
set -eu
apk add --no-cache curl bash file jq tor i2pd tzdata ca-certificates
addgroup -S "$INTERNAL_NAME"
adduser -S -D -H -G "$INTERNAL_NAME" "$INTERNAL_NAME"
chown "$INTERNAL_NAME:$INTERNAL_NAME" /test

FAILURES=0
SERVER_PID=
fail() { echo "FAIL: $*" >&2; FAILURES=$((FAILURES + 1)); }
check() { description=$1; shift; if "$@" >/dev/null 2>&1; then echo "PASS: $description"; else fail "$description"; fi; }
check_url() {
    description=$1
    url=$2
    if curl -q -LSsf --max-time 10 "$url" >/dev/null; then
        echo "PASS: $description"
    else
        if [[ "$url" == *healthz* ]]; then
            status=$(curl -q -sS --max-time 10 -o /test/health-failure "$url" -w '%{http_code}' || true)
            echo "Health diagnostic: $url returned HTTP ${status:-unknown}" >&2
            cat /test/health-failure >&2
        fi
        fail "$description"
    fi
}
check_accept() {
    description=$1
    accept=$2
    expected=$3
    url=$4
    content_type=$(curl -q -LSsf --max-time 10 -H "Accept: $accept" -o /test/response "$url" -w '%{content_type}') || {
        if [[ "$url" == *healthz* ]]; then
            status=$(curl -q -sS --max-time 10 -H "Accept: $accept" -o /test/health-failure "$url" -w '%{http_code}' || true)
            echo "Health diagnostic: Accept $accept at $url returned HTTP ${status:-unknown}" >&2
            cat /test/health-failure >&2
        fi
        fail "$description request"
        return
    }
    case "$content_type" in
        "$expected"*) echo "PASS: $description" ;;
        *) fail "$description (Content-Type: $content_type)" ;;
    esac
}

check 'server version' "/app/$SERVER_BINARY" --version
check 'server help' "/app/$SERVER_BINARY" --help
check 'CLI version' "/app/$CLIENT_BINARY" --version
check 'CLI help' "/app/$CLIENT_BINARY" --help
check 'server binary metadata' file "/app/$SERVER_BINARY"
check 'CLI binary metadata' file "/app/$CLIENT_BINARY"

cp "/app/$SERVER_BINARY" /test/renamed-server
cp "/app/$CLIENT_BINARY" /test/renamed-cli
if /test/renamed-server --help 2>&1 | grep -F 'renamed-server [flags]' >/dev/null; then
    echo 'PASS: server binary rename'
else
    fail 'server binary rename'
fi
if /test/renamed-cli --help 2>&1 | grep -F 'renamed-cli [query]' >/dev/null; then
    echo 'PASS: CLI binary rename'
else
    fail 'CLI binary rename'
fi

mkdir -p /test/config/server.d
cat > /test/config/server.d/integration-test.yml <<'EOF'
server:
  tor:
    expose: true
  i2p:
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
    auth_failures:
      requests: 500
    global_burst: 5000
EOF

"/app/$SERVER_BINARY" --address 0.0.0.0 --port 64580 --config /test/config --data /test/data --log /test/logs --debug >"/test/$SERVER_BINARY-server.log" 2>&1 &
SERVER_PID=$!
ready=0
for attempt in $(seq 1 30); do
    if curl -q -LSsf --max-time 2 http://127.0.0.1:64580/server/healthz >/dev/null 2>&1; then
        ready=1
        break
    fi
    sleep 1
done
if [ "$ready" -eq 1 ]; then
    echo 'PASS: server starts and health endpoint answers'
    if [ "$(stat -c %U "/proc/$SERVER_PID")" = "$INTERNAL_NAME" ]; then
        echo 'PASS: server runs as its dedicated service account'
    else
        fail 'server runs as its dedicated service account'
    fi
else
    fail 'server starts and health endpoint answers'
fi

BASE=http://127.0.0.1:64580
OPERATOR_TOKEN=$(awk '/^server:/{in_server=1;next} /^[^[:space:]]/{in_server=0} in_server && /^  token:/{sub(/^  token:[[:space:]]*/, ""); gsub(/["\047]/, ""); print; exit}' /test/config/secrets.yml)
if [ -n "$OPERATOR_TOKEN" ] && [ "$(stat -c '%a' /test/config/secrets.yml)" = 600 ]; then
    echo 'PASS: operator token is stored in a private secrets file'
else
    fail 'operator token is stored in a private secrets file'
fi

auth_status=$(curl -q -sS -o /test/auth-response -w '%{http_code}' "$BASE/api/v1/server/auth/check")
[ "$auth_status" = 401 ] && echo 'PASS: auth check rejects missing credentials' || fail 'auth check rejects missing credentials'
auth_status=$(curl -q -sS -o /test/auth-response -w '%{http_code}' -H 'Authorization: Bearer wrong-token' "$BASE/api/v1/server/auth/check")
[ "$auth_status" = 401 ] && echo 'PASS: auth check rejects invalid credentials' || fail 'auth check rejects invalid credentials'
auth_status=$(curl -q -sS -o /test/auth-response -w '%{http_code}' "$BASE/api/v1/server/auth/check?token=$OPERATOR_TOKEN")
[ "$auth_status" = 401 ] && echo 'PASS: auth check rejects query-string credentials' || fail 'auth check rejects query-string credentials'
auth_status=$(curl -q -sS -o /test/auth-response -w '%{http_code}' -H 'Accept: application/json' -H "Authorization: Bearer $OPERATOR_TOKEN" "$BASE/api/v1/server/auth/check")
if [ "$auth_status" = 200 ] && jq -e '.data.kind == "operator"' /test/auth-response >/dev/null; then
    echo 'PASS: auth check accepts the operator bearer token'
else
    fail 'auth check accepts the operator bearer token'
fi
auth_status=$(curl -q -sS -o /test/debug-response -w '%{http_code}' "$BASE/debug/vars")
[ "$auth_status" = 401 ] && echo 'PASS: debug endpoint rejects missing credentials' || fail 'debug endpoint rejects missing credentials'
auth_status=$(curl -q -sS -o /test/debug-response -w '%{http_code}' -H 'Authorization: Bearer wrong-token' "$BASE/debug/vars")
[ "$auth_status" = 401 ] && echo 'PASS: debug endpoint rejects invalid credentials' || fail 'debug endpoint rejects invalid credentials'
auth_status=$(curl -q -sS -o /test/debug-response -w '%{http_code}' "$BASE/debug/vars?token=$OPERATOR_TOKEN")
[ "$auth_status" = 401 ] && echo 'PASS: debug endpoint rejects query-string credentials' || fail 'debug endpoint rejects query-string credentials'
auth_status=$(curl -q -sS -o /test/debug-response -w '%{http_code}' -H 'Accept: application/json' -H "Authorization: Bearer $OPERATOR_TOKEN" "$BASE/debug/vars")
if [ "$auth_status" = 200 ] && jq -e 'type == "object"' /test/debug-response >/dev/null; then
    if grep -F "$OPERATOR_TOKEN" /test/debug-response >/dev/null; then fail 'debug variables redact credentials'; else echo 'PASS: operator can read redacted debug variables'; fi
else
    fail 'operator can read redacted debug variables'
fi
auth_status=$(curl -q -sS -o /test/debug-error -w '%{http_code}' -H 'Accept: text/html' -H "Authorization: Bearer $OPERATOR_TOKEN" "$BASE/debug/error500")
if [ "$auth_status" = 500 ] && grep -qi 'internal server error' /test/debug-error; then
    echo 'PASS: debug error endpoint renders the themed 500 page'
else
    fail 'debug error endpoint renders the themed 500 page'
fi

auth_status=$(curl -q -sS -o /test/owner-response -w '%{http_code}' -H 'Accept: application/json' -X POST "$BASE/api/v1/server/preferences/tokens/primary")
if [ "$auth_status" = 201 ]; then
    OWNER_TOKEN=$(jq -r '.data.owner_token' /test/owner-response)
    echo 'PASS: unauthenticated first-run setup issues a primary owner token'
else
    fail 'unauthenticated first-run setup issues a primary owner token'
    OWNER_TOKEN=
fi
if [ -n "$OWNER_TOKEN" ]; then
    auth_status=$(curl -q -sS -o /test/auth-response -w '%{http_code}' -H 'Accept: application/json' -H "Authorization: Bearer $OWNER_TOKEN" "$BASE/api/v1/server/auth/check")
    if [ "$auth_status" = 200 ] && jq -e '.data.kind == "owner"' /test/auth-response >/dev/null; then
        echo 'PASS: auth check accepts the owner bearer token'
    else
        fail 'auth check accepts the owner bearer token'
    fi
    auth_status=$(curl -q -sS -o /test/debug-response -w '%{http_code}' -H 'Accept: application/json' -H "Authorization: Bearer $OWNER_TOKEN" "$BASE/debug/vars")
    [ "$auth_status" = 403 ] && echo 'PASS: debug endpoint forbids owner credentials' || fail "debug endpoint forbids owner credentials (HTTP $auth_status)"
    auth_status=$(curl -q -sS -o /test/linked-response -w '%{http_code}' -H 'Accept: application/json' -H "Authorization: Bearer $OWNER_TOKEN" -H 'Content-Type: application/json' -d '{"name":"docker-test-linked"}' "$BASE/api/v1/server/preferences/tokens")
    if [ "$auth_status" = 201 ]; then
        LINKED_TOKEN=$(jq -r '.data.linked_token' /test/linked-response)
        echo 'PASS: primary owner token creates a linked token'
        auth_status=$(curl -q -sS -o /test/owner-response -w '%{http_code}' -H 'Accept: application/json' -H "Authorization: Bearer $LINKED_TOKEN" "$BASE/api/v1/server/preferences/tokens")
        [ "$auth_status" = 403 ] && echo 'PASS: linked token is forbidden from primary token management' || fail 'linked token is forbidden from primary token management'
    else
        fail 'primary owner token creates a linked token'
        LINKED_TOKEN=
    fi
    if "/app/$CLIENT_BINARY" --server "$BASE" --token "$OWNER_TOKEN" --output json --color no search New_York >/test/cli-owner.out 2>/test/cli-owner.err; then
        if jq -e 'type == "object" or type == "array"' /test/cli-owner.out >/dev/null; then
            echo 'PASS: authenticated CLI timezone search'
        else
            fail 'authenticated CLI timezone search returns JSON'
        fi
    else
        fail 'authenticated CLI timezone search'
    fi
    if "/app/$CLIENT_BINARY" --server "$BASE" --token invalid-owner-token --output json --color no token list >/test/cli-invalid.out 2>/test/cli-invalid.err; then
        fail 'CLI rejects an invalid bearer token'
    elif grep -qi 'unauthorized\|invalid\|token\|credential' /test/cli-invalid.err; then
        echo 'PASS: CLI reports invalid bearer credentials'
    else
        fail 'CLI reports a clear invalid-credential error'
    fi
    if "/app/$CLIENT_BINARY" --server "$BASE" --token "$OWNER_TOKEN" --output json --color no token create --name docker-cli-test >/test/cli-token-create.out 2>/test/cli-token-create.err; then
        CLI_TOKEN_ID=$(jq -r '.id // empty' /test/cli-token-create.out)
        if [ -n "$CLI_TOKEN_ID" ] && "/app/$CLIENT_BINARY" --server "$BASE" --token "$OWNER_TOKEN" --output json --color no token rename "$CLI_TOKEN_ID" docker-cli-renamed >/test/cli-token-rename.out 2>/test/cli-token-rename.err; then
            if "/app/$CLIENT_BINARY" --server "$BASE" --token "$OWNER_TOKEN" --output json --color no token list >/test/cli-token-list.out 2>/test/cli-token-list.err && jq -e --arg id "$CLI_TOKEN_ID" '.linked[] | select(.id == $id and .name == "docker-cli-renamed")' /test/cli-token-list.out >/dev/null; then
                echo 'PASS: authenticated CLI token create, rename, and list'
            else
                fail 'authenticated CLI token create, rename, and list'
            fi
            if "/app/$CLIENT_BINARY" --server "$BASE" --token "$OWNER_TOKEN" --output json --color no token revoke "$CLI_TOKEN_ID" >/test/cli-token-revoke.out 2>/test/cli-token-revoke.err; then
                echo 'PASS: authenticated CLI token revoke'
            else
                fail 'authenticated CLI token revoke'
            fi
        else
            fail 'authenticated CLI token create and rename'
        fi
    else
        fail 'authenticated CLI token create'
    fi
fi

check 'Tor health contract' sh -c "curl -q -LSsf --max-time 10 -H 'Accept: application/json' '$BASE/api/v1/server/healthz' | jq -e '.features.tor | .enabled == true and has(\"running\") and has(\"hostname\") and (.status == \"starting\" or .status == \"healthy\" or .status == \"unavailable\")' >/dev/null"
check 'I2P health contract' sh -c "curl -q -LSsf --max-time 10 -H 'Accept: application/json' '$BASE/api/v1/server/healthz' | jq -e '.features.i2p | .enabled == true and .provider == \"i2pd\" and has(\"running\") and has(\"hostname\") and (.status == \"starting\" or .status == \"healthy\" or .status == \"unavailable\")' >/dev/null"

echo 'Waiting for managed Tor and I2P overlays...'
TOR_DONE=0
I2P_DONE=0
STARTED_AT=$(date +%s)
while [ "$TOR_DONE" -eq 0 ] || [ "$I2P_DONE" -eq 0 ]; do
    HEALTH=$(curl -q -LSsf --max-time 10 -H 'Accept: application/json' "$BASE/api/v1/server/healthz" 2>/dev/null || true)
    ELAPSED=$(( $(date +%s) - STARTED_AT ))
    if [ "$TOR_DONE" -eq 0 ]; then
        TOR_STATUS=$(printf '%s' "$HEALTH" | jq -r '.features.tor.status // "unavailable"' 2>/dev/null || printf unavailable)
        TOR_HOST=$(printf '%s' "$HEALTH" | jq -r '.features.tor.hostname // ""' 2>/dev/null || true)
        TOR_CHECK=$(printf '%s' "$HEALTH" | jq -r '.checks.tor // ""' 2>/dev/null || true)
        if [ "$TOR_STATUS" = healthy ] && printf '%s' "$TOR_HOST" | grep -E '\.onion$' >/dev/null && [ "$TOR_CHECK" = ok ]; then
            echo 'PASS: Tor became healthy with a v3 onion hostname'
            TOR_DONE=1
        elif [ "$ELAPSED" -ge "$TOR_WAIT" ]; then
            if [ "$REQUIRE_OVERLAY" = 1 ]; then fail 'Tor became healthy with a v3 onion hostname'; else echo 'SKIP: Tor bootstrap did not complete before TOR_WAIT'; fi
            TOR_DONE=1
        fi
    fi
    if [ "$I2P_DONE" -eq 0 ]; then
        I2P_STATUS=$(printf '%s' "$HEALTH" | jq -r '.features.i2p.status // "unavailable"' 2>/dev/null || printf unavailable)
        I2P_HOST=$(printf '%s' "$HEALTH" | jq -r '.features.i2p.hostname // ""' 2>/dev/null || true)
        I2P_PROVIDER=$(printf '%s' "$HEALTH" | jq -r '.features.i2p.provider // "none"' 2>/dev/null || printf none)
        I2P_CHECK=$(printf '%s' "$HEALTH" | jq -r '.checks.i2p // ""' 2>/dev/null || true)
        if [ "$I2P_STATUS" = healthy ] && [ "$I2P_PROVIDER" = i2pd ] && printf '%s' "$I2P_HOST" | grep -E '\.b32\.i2p$' >/dev/null && [ "$I2P_CHECK" = ok ]; then
            echo 'PASS: I2P became healthy with a b32 hostname'
            I2P_DONE=1
        elif [ "$ELAPSED" -ge "$I2P_WAIT" ]; then
            if [ "$REQUIRE_OVERLAY" = 1 ]; then fail 'I2P became healthy with a b32 hostname'; else echo 'SKIP: I2P bootstrap did not complete before I2P_WAIT'; fi
            I2P_DONE=1
        fi
    fi
    if [ "$TOR_DONE" -eq 0 ] || [ "$I2P_DONE" -eq 0 ]; then sleep 5; fi
done

health_status=$(curl -q -sS --max-time 10 -H 'Accept: application/json' -o /test/health-response "$BASE/api/v1/server/healthz" -w '%{http_code}')
if [ "$health_status" != 200 ]; then
    echo "Health diagnostic: HTTP $health_status" >&2
    cat /test/health-response >&2
    tail -n 40 "/test/$SERVER_BINARY-server.log" >&2
fi

if [ -d /test/data/tor ]; then
    check 'Tor config directory permissions' test "$(stat -c '%a' /test/config/tor)" = 700
    check 'Tor data directory permissions' test "$(stat -c '%a' /test/data/tor)" = 700
    check 'Tor site directory permissions' test "$(stat -c '%a' /test/data/tor/site)" = 700
    check 'Tor configuration exists' test -s /test/config/tor/torrc
    if [ "$TOR_STATUS" = healthy ]; then
        check 'Tor hostname file exists' test -s /test/data/tor/site/hostname
    fi
fi
if [ -d /test/data/i2p/site ]; then
    check 'I2P config file exists' test -s /test/config/i2p/i2pd.conf
    check 'I2P site directory permissions' test "$(stat -c '%a' /test/data/i2p/site)" = 700
    if [ "$I2P_STATUS" = healthy ]; then
        check 'I2P site key persists' test -s /test/data/i2p/site/site-keys.dat
    fi
    check 'I2P tunnel config remains empty' sh -c '[ ! -s /test/config/i2p/tunnels.conf ] && [ -z "$(find /test/config/i2p/tunnels.d -type f -print -quit 2>/dev/null)" ]'
fi
check_url 'timezone list API' "$BASE/api/v1/timezones"
check_url 'timezone JSON dataset' "$BASE/api/v1/timezones.json"
check_url 'timezone search API' "$BASE/api/v1/timezones/search?q=New_York"
check_url 'timezone offset API' "$BASE/api/v1/timezones/offset/-5"
check_url 'timezone abbreviation API' "$BASE/api/v1/timezones/abbr/EST"
check_url 'timezone IANA lookup API' "$BASE/api/v1/timezones/utc/America/New_York"
check_url 'timezone display-name lookup API' "$BASE/api/v1/timezones/value/Eastern%20Standard%20Time"
check_url 'random timezone API' "$BASE/api/v1/timezones/random"
check_url 'current timezone API' "$BASE/api/v1/timezones/current/America/New_York"
check_url 'statistics API' "$BASE/api/v1/stats"
check_url 'count API' "$BASE/api/v1/count"
check_url 'timezone text list' "$BASE/api/v1/timezones.txt"
check_url 'timezone text search' "$BASE/api/v1/timezones/search.txt?q=New_York"
check_url 'random timezone text' "$BASE/api/v1/timezones/random.txt"
check_url 'statistics text' "$BASE/api/v1/stats.txt"
check_url 'count text' "$BASE/api/v1/count.txt"
check_url 'home page' "$BASE/"
check_url 'rendered timezone list' "$BASE/timezones"
check_url 'rendered search page' "$BASE/timezones/search?q=New_York"
check_url 'rendered random page' "$BASE/timezones/random"
check_url 'rendered statistics page' "$BASE/stats"
check_url 'rendered count page' "$BASE/count"
check_url 'Swagger docs page' "$BASE/server/docs/swagger"
check_url 'GraphQL workbench page' "$BASE/server/docs/graphql"
check_url 'OpenAPI description' "$BASE/api/v1/server/swagger"
check 'GraphQL endpoint' sh -c "curl -q -LSsf --max-time 10 -H 'Accept: application/json' -H 'Content-Type: application/json' -d '{\"query\":\"{ timezones { value } }\"}' '$BASE/api/v1/server/graphql' | jq -e . >/dev/null"
check 'GraphQL GET endpoint' sh -c "curl -q -G -LSsf --max-time 10 -H 'Accept: application/json' --data-urlencode 'query={ timezones { value } }' '$BASE/api/v1/server/graphql' | jq -e . >/dev/null"
check 'GraphQL GET alias' sh -c "curl -q -G -LSsf --max-time 10 -H 'Accept: application/json' --data-urlencode 'query={ timezones { value } }' '$BASE/api/graphql' | jq -e . >/dev/null"
check_url 'sitemap' "$BASE/sitemap.xml"
check_url 'Atom feed' "$BASE/feed.xml"
check_url 'RSS feed' "$BASE/rss.xml"
check_url 'robots.txt' "$BASE/robots.txt"
check_url 'security.txt' "$BASE/.well-known/security.txt"
check_url 'llms.txt' "$BASE/llms.txt"
check_url 'text health endpoint' "$BASE/server/healthz.txt"
check_url 'versioned text health endpoint' "$BASE/api/v1/server/healthz.txt"

for route in \
    /api/v1/ /api/v1/server/about /api/v1/server/help /api/v1/server/privacy \
    /api/v1/server/terms /api/v1/server/healthz /api/v1/timezones \
    /api/v1/timezones.json /api/v1/timezones/search?q=New_York \
    /api/v1/timezones/offset/-5 /api/v1/timezones/abbr/EST \
    /api/v1/timezones/utc/America/New_York \
    /api/v1/timezones/value/Eastern%20Standard%20Time \
    /api/v1/timezones/random /api/v1/timezones/current/America/New_York \
    /api/v1/stats /api/v1/count; do
    check_accept "JSON negotiation $route" application/json application/json "$BASE$route"
    check_accept "plain-text negotiation $route" text/plain text/plain "$BASE$route"
done

for route in \
    / /timezones /timezones/search?q=New_York /timezones/random \
    /timezones/offset/-5 /timezones/abbr/EST \
    /timezones/utc/America/New_York \
    /timezones/value/Eastern%20Standard%20Time \
    /timezones/current/America/New_York /stats /count \
    /server/about /server/help /server/healthz /server/privacy /server/terms \
    /server/docs/swagger /server/docs/graphql; do
    check_accept "HTML negotiation $route" text/html text/html "$BASE$route"
    check_accept "plain-text negotiation $route" text/plain text/plain "$BASE$route"
done

check 'GraphQL JSON response' sh -c "curl -q -LSsf --max-time 10 -H 'Accept: application/json' -H 'Content-Type: application/json' -d '{\"query\":\"{ timezones { value } }\"}' '$BASE/api/v1/server/graphql' | jq -e . >/dev/null"
check 'GraphQL plain-text response' sh -c "curl -q -LSsf --max-time 10 -H 'Accept: text/plain' -H 'Content-Type: application/json' -d '{\"query\":\"{ timezones { value } }\"}' '$BASE/api/v1/server/graphql' | grep 'value' >/dev/null"

if [ -n "$SERVER_PID" ]; then
    kill "$SERVER_PID" >/dev/null 2>&1 || true
    wait "$SERVER_PID" >/dev/null 2>&1 || true
fi

if [ "$FAILURES" -ne 0 ]; then
    echo "$FAILURES check(s) failed" >&2
    exit 1
fi
echo 'All Docker binary checks passed.'
ALPINE_TEST
