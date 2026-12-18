#!/usr/bin/env bash
# Dashboard smoke / render test (NOT an interactive end-to-end suite).
#
# What it does:
#   1. build menshen, create the SQLite schema, seed it from mock.sql
#   2. start the service against the seeded DB
#   3. load every dashboard page in headless Chrome and fail on console
#      errors, failed resource loads, or missing rendered content
#
# What it covers: page boot, Alpine component registration, asset loading,
# and data rendering against real seeded data.
# What it does NOT cover: user interactions (click / type / navigation flows),
# cross-browser behavior, or visual regression. For those, use a real browser
# driver such as Playwright instead of raw Chrome flags.
#
# Dependencies (all present on GitHub ubuntu-latest runners): go, sqlite3,
# python3, and Google Chrome / Chromium.
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT"

# Runtime artifacts live in a repo-local gitignored dir (never /tmp).
WORK="$ROOT/.e2e-run"
BIN="$WORK/menshen"
DB="$WORK/menshen.db"
CFG="$WORK/config.toml"
SERVER_PID=""

cleanup() {
    if [ -n "$SERVER_PID" ]; then
        kill "$SERVER_PID" 2>/dev/null || true
        wait "$SERVER_PID" 2>/dev/null || true
    fi
    rm -rf "$WORK"
}
trap cleanup EXIT

fail() { echo "FAIL: $*" >&2; exit 1; }

find_chrome() {
    local c
    for c in google-chrome-stable google-chrome chromium-browser chromium; do
        if command -v "$c" >/dev/null 2>&1; then command -v "$c"; return 0; fi
    done
    local mac="/Applications/Google Chrome.app/Contents/MacOS/Google Chrome"
    if [ -x "$mac" ]; then echo "$mac"; return 0; fi
    return 1
}

free_port() {
    python3 -c 'import socket; s=socket.socket(); s.bind(("127.0.0.1",0)); print(s.getsockname()[1]); s.close()'
}

start_server() {
    "$BIN" -config "$CFG" >"$WORK/server.log" 2>&1 &
    SERVER_PID=$!
    for _ in $(seq 1 50); do
        if curl -fsS -o /dev/null "http://127.0.0.1:$WEB_PORT/" 2>/dev/null; then return 0; fi
        if ! kill -0 "$SERVER_PID" 2>/dev/null; then break; fi
        sleep 0.2
    done
    echo "---- server.log ----" >&2; cat "$WORK/server.log" >&2
    fail "server did not become ready on port $WEB_PORT"
}

stop_server() {
    [ -n "$SERVER_PID" ] || return 0
    kill "$SERVER_PID" 2>/dev/null || true
    wait "$SERVER_PID" 2>/dev/null || true
    SERVER_PID=""
}

CHROME="$(find_chrome)" || { echo "SKIP: no Chrome/Chromium found"; exit 0; }
command -v sqlite3 >/dev/null 2>&1 || fail "sqlite3 not found"
command -v python3 >/dev/null 2>&1 || fail "python3 not found"

rm -rf "$WORK"; mkdir -p "$WORK"
API_PORT="$(free_port)"
WEB_PORT="$(free_port)"

cat > "$CFG" <<EOF
listen = "127.0.0.1:$API_PORT"
dashboard_listen = "127.0.0.1:$WEB_PORT"
[auth]
enable = false
[storage]
path = "$DB"
retention_days = 0
[providers.mock]
base_url = "http://127.0.0.1:9"
api_key = "mock"
EOF

echo "==> building menshen"
go build -o "$BIN" .

# mock.sql assumes the schema already exists: start once to create it, stop,
# seed, then start again so the session indexer backfills sessions A/B/C.
echo "==> creating schema"
start_server
stop_server

echo "==> seeding mock.sql"
sqlite3 "$DB" < "$ROOT/e2e/mock.sql"

echo "==> starting service (backfill sessions)"
start_server

# Console messages that indicate a real page problem (GPU/dbus noise is not
# tagged CONSOLE, so it is excluded by the first grep).
ERR_RE='Uncaught|Expression Error|ReferenceError|TypeError|SyntaxError|is not defined|is not a function|Cannot read propert|Failed to load resource|net::ERR|404 \(Not Found\)'

PASS=0
check_page() {
    local path="$1" heading="$2" marker="${3:-}"
    local url="http://127.0.0.1:$WEB_PORT$path"
    local code dom="$WORK/dom.html" con="$WORK/console.log"
    code="$(curl -s -o /dev/null -w '%{http_code}' "$url")"
    [ "$code" = "200" ] || fail "$path returned HTTP $code"

    # --virtual-time-budget fast-forwards the async fetch + Alpine render so the
    # dumped DOM contains real data. Chart.js animation can keep virtual time
    # from expiring, so Chrome may not exit on its own: run it in the background,
    # wait until dump-dom has written a complete document, then stop it.
    "$CHROME" --headless=new --disable-gpu --no-sandbox --disable-dev-shm-usage \
        --no-first-run --no-default-browser-check --disable-extensions \
        --disable-background-networking --disable-sync --mute-audio \
        --user-data-dir="$WORK/profile" --virtual-time-budget=8000 \
        --enable-logging=stderr --v=0 --dump-dom "$url" 2>"$con" >"$dom" &
    local cpid=$!
    for _ in $(seq 1 40); do
        grep -q '</html>' "$dom" 2>/dev/null && break
        kill -0 "$cpid" 2>/dev/null || break
        sleep 0.5
    done
    kill "$cpid" 2>/dev/null || true
    wait "$cpid" 2>/dev/null || true

    if grep -E 'CONSOLE' "$con" | grep -Ei "$ERR_RE" >&2; then
        fail "$path has console errors (see above)"
    fi
    grep -q "$heading" "$dom" || fail "$path missing heading '$heading' (page did not render)"
    if [ -n "$marker" ]; then
        grep -q "$marker" "$dom" || fail "$path missing data marker '$marker' (mock data did not render)"
    fi
    echo "  ok: $path"
    PASS=$((PASS + 1))
}

echo "==> checking pages with headless Chrome"
check_page "/"        "Requests Trend"           "gpt-4o"
check_page "/logs"    "Audit Logs"               "mock-req"
check_page "/sessions" "Sessions"                "Refactor the auth middleware"
check_page "/routes"  "Simulate Request Routing"
check_page "/config"  "Effective TOML"

echo "PASS: $PASS pages rendered without console errors"
