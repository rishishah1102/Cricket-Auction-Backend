#!/usr/bin/env bash
# Shared helpers for the smoke scripts. Source this file; do not execute it.
#
#   BASE        API origin (default http://localhost:8080)
#   SERVER_LOG  file the server's output is tee'd into (needed by `login`)
#   WS_BASE     WebSocket origin for wsclient (default: BASE with ws://)
#
# Start the server with:  go run ./cmd/server 2>&1 | tee "$SERVER_LOG"

BASE="${BASE:-http://localhost:8080}"
API="$BASE/api/v1"
WS_BASE="${WS_BASE:-ws${BASE#http}}"
SMOKE_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
ROOT="$(cd "$SMOKE_DIR/../.." && pwd)"

LAST_STATUS=""
LAST_BODY=""
PASSED=0
FAILED=0

command -v jq >/dev/null || { echo "jq is required" >&2; exit 2; }
command -v curl >/dev/null || { echo "curl is required" >&2; exit 2; }

# req METHOD PATH [JSON] [TOKEN]
# Calls $API$PATH, stores LAST_STATUS / LAST_BODY and prints them.
# Aborts when a non-empty body is not valid JSON.
req() {
  local method="$1" path="$2" body="${3:-}" token="${4:-}"
  local args=(-sS -X "$method" -o - -w '\n%{http_code}' "$API$path")
  [[ -n "$body" ]] && args+=(-H 'Content-Type: application/json' --data "$body")
  [[ -n "$token" ]] && args+=(-H "Authorization: Bearer $token")
  local out
  out="$(curl "${args[@]}")" || { echo "FATAL: curl failed for $method $path" >&2; exit 2; }
  LAST_STATUS="${out##*$'\n'}"
  LAST_BODY="${out%$'\n'*}"
  if [[ -n "$LAST_BODY" ]] && ! jq -e . >/dev/null 2>&1 <<<"$LAST_BODY"; then
    echo "FATAL: $method $path returned non-JSON body: $LAST_BODY" >&2
    exit 2
  fi
  echo "-> $method $path  [$LAST_STATUS] ${LAST_BODY:-<empty>}"
}

# expect STATUS [JQ_FILTER EXPECTED]
# Asserts on the last response. EXPECTED is compared with `jq -r` output.
expect() {
  local status="$1" filter="${2:-}" want="${3:-}"
  if [[ "$LAST_STATUS" != "$status" ]]; then
    echo "   FAIL status: want $status got $LAST_STATUS"
    FAILED=$((FAILED + 1))
    return 1
  fi
  if [[ -n "$filter" ]]; then
    local got
    got="$(jq -r "$filter" <<<"$LAST_BODY" 2>/dev/null)"
    if [[ "$got" != "$want" ]]; then
      echo "   FAIL $filter: want '$want' got '$got'"
      FAILED=$((FAILED + 1))
      return 1
    fi
  fi
  echo "   ok   $status ${filter:+$filter == $want}"
  PASSED=$((PASSED + 1))
}

# otp_lines: number of dev "otp email" lines in the server log so far.
otp_lines() { grep -c 'otp email' "${SERVER_LOG:?SERVER_LOG must be set}" || true; }

# wait_code PREV_COUNT: waits for a new "otp email" line and prints its 6-digit code.
wait_code() {
  local prev="$1" i line
  for i in $(seq 1 50); do
    if [[ "$(otp_lines)" -gt "$prev" ]]; then
      line="$(grep 'otp email' "$SERVER_LOG" | tail -n 1)"
      sed -E 's/.*code is ([0-9]{6}).*/\1/' <<<"$line"
      return 0
    fi
    sleep 0.1
  done
  echo "FATAL: no new 'otp email' line in $SERVER_LOG" >&2
  exit 2
}

# login EMAIL: request + verify an OTP; exports TOKEN, REFRESH, USER_ID, IS_NEW.
login() {
  local email="$1" prev code
  prev="$(otp_lines)"
  req POST /auth/otp/request "{\"email\":\"$email\"}"
  expect 202 .data.sent true || exit 2
  code="$(wait_code "$prev")"
  req POST /auth/otp/verify "{\"email\":\"$email\",\"code\":\"$code\"}"
  expect 200 .data.user.email "$(tr '[:upper:]' '[:lower:]' <<<"$email")" || exit 2
  TOKEN="$(jq -r .data.accessToken <<<"$LAST_BODY")"
  REFRESH="$(jq -r .data.refreshToken <<<"$LAST_BODY")"
  USER_ID="$(jq -r .data.user.id <<<"$LAST_BODY")"
  IS_NEW="$(jq -r .data.isNew <<<"$LAST_BODY")"
  export TOKEN REFRESH USER_ID IS_NEW
}

# dbtool ARGS...: edits the dev database directly (reads .env in the repo root).
dbtool() { (cd "$ROOT" && go run scripts/smoke/dbtool/main.go "$@"); }

# goroutines: prints the server's goroutine count (dev-only, localhost-only route).
goroutines() {
  curl -sS -H 'Connection: close' "$BASE/debug/goroutines" | jq -r .data.goroutines
}

# goroutines_settled: the minimum of 10 reads 200 ms apart. The Mongo driver's
# heartbeats to an Atlas replica set add ~3 goroutines for a moment every few
# seconds even when the server is idle; a leak would show in every read.
goroutines_settled() {
  local min="" g _
  for _ in 1 2 3 4 5 6 7 8 9 10; do
    g="$(goroutines)"
    if [[ -z "$min" || "$g" -lt "$min" ]]; then min="$g"; fi
    sleep 0.2
  done
  echo "$min"
}

# wsclient ARGS...: runs the WebSocket smoke client, built once per script
# run ($$ is the same in subshells, so command substitutions share the build).
WSCLIENT_BIN="${TMPDIR:-/tmp}/smoke-wsclient-$$"
wsclient() {
  if [[ ! -x "$WSCLIENT_BIN" ]]; then
    (cd "$ROOT" && go build -o "$WSCLIENT_BIN" scripts/smoke/wsclient/main.go) || { echo "FATAL: wsclient build failed" >&2; exit 2; }
  fi
  (cd "$ROOT" && "$WSCLIENT_BIN" "$@")
}

# ws_run FILE [FLAGS...]: runs a wsclient scenario from FILE (a path, or
# <(cat <<EOF ... EOF)) and adds its passed/failed totals to PASSED/FAILED.
ws_run() {
  local file="$1"; shift
  local out
  out="$(mktemp)"
  wsclient -base "$WS_BASE" "$@" < "$file" | tee "$out"
  ws_tally "$out"
  rm -f "$out"
}

# ws_tally FILE: adds the totals of a saved wsclient output to PASSED/FAILED.
ws_tally() {
  local last
  last="$(tail -n 1 "$1")"
  if [[ "$last" =~ ^passed:\ ([0-9]+)\ failed:\ ([0-9]+)$ ]]; then
    PASSED=$((PASSED + BASH_REMATCH[1]))
    FAILED=$((FAILED + BASH_REMATCH[2]))
  else
    echo "   FAIL wsclient did not finish: $last"
    FAILED=$((FAILED + 1))
  fi
}

# check LABEL RC: records a shell-level assertion (RC 0 = ok).
check() { if [[ "$2" == 0 ]]; then echo "   ok   $1"; PASSED=$((PASSED + 1)); else echo "   FAIL $1"; FAILED=$((FAILED + 1)); fi; }

# summary: prints totals and exits non-zero when anything failed.
summary() {
  echo
  echo "passed: $PASSED  failed: $FAILED"
  [[ "$FAILED" -eq 0 ]]
}
