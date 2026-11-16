#!/usr/bin/env bash
# Smoke test for the Cricbuzz client, usage meter and helper routes, entirely
# offline (CRICBUZZ_FIXTURE_DIR). It manages its own server on $SMOKE_PORT
# (default 8093) and never uses the real RapidAPI key.
#
#   SMOKE_PORT=8097 scripts/smoke/season_cricbuzz.sh
#
# Needs the repo's .env in the repo root (Mongo, secrets). Run from anywhere.
set -uo pipefail
cd "$(dirname "$0")"
export SMOKE_PORT="${SMOKE_PORT:-8093}"
BASE="http://localhost:$SMOKE_PORT"
# shellcheck source=lib.sh
source ./lib.sh

TMP="$(mktemp -d)"
SERVER_LOG="$TMP/server.log"
: >"$SERVER_LOG"
trap 'server_stop -9; rm -rf "$TMP" "$DBTOOL_BIN" "$SERVER_BIN" "$SERVER_BIN.pid" "$SERVER_REFUSE_OUT" "$WSCLIENT_BIN"' EXIT

CB_DIR="$TMP/cb"
mkdir -p "$CB_DIR"
cp "$ROOT"/scripts/smoke/fixtures/cricbuzz/*.json "$CB_DIR"/

echo "== reset this month's fixture counter and cache"
MONTH="$(date -u +%Y-%m)"
dbtool del cricbuzz_usage "fixture:$MONTH"
dbtool del cricbuzz_cache "fixture:recent"

echo "== start server in fixture mode, quota 3"
server_start CRICBUZZ_FIXTURE_DIR="$CB_DIR" CRICBUZZ_MONTHLY_QUOTA=3
# shellcheck source=season_fixture.sh
source ./season_fixture.sh

echo "== access: local auction, owner, viewer, outsider"
req GET "/auctions/$LAID/cricbuzz/matches" "" "$TA"
expect 409 .error.code NOT_FANTASY
expect 409 .error.message "Season points are for fantasy auctions only."
req GET "/auctions/$AID/cricbuzz/matches" "" "$TO1"
expect 403 .error.code FORBIDDEN
req GET "/auctions/$AID/cricbuzz/matches" "" "$TV"
expect 403 .error.code FORBIDDEN
req GET "/auctions/$AID/cricbuzz/matches" "" "$TX"
expect 404 .error.code NOT_FOUND
req GET "/auctions/$AID/cricbuzz/usage" "" "$TO1"
expect 403 .error.code FORBIDDEN

echo "== first read fetches, second is cached"
req GET "/auctions/$AID/cricbuzz/matches" "" "$TA"
expect 200 .data.cached false
expect 200 "[.data.matches[].id] | contains([$M1, $M2])" true
expect 200 ".data.matches[] | select(.id==$M1) | .team1.short + \"-\" + .team2.short" HYD-MUM
expect 200 ".data.matches[] | select(.id==$M1) | .startsAt | startswith(\"2026-\")" true
TOTAL="$(jq '.data.matches | length' <<<"$LAST_BODY")"
req GET "/auctions/$AID/cricbuzz/matches" "" "$TA"
expect 200 .data.cached true

echo "== q filters by series or team name, case-insensitively"
req GET "/auctions/$AID/cricbuzz/matches?q=abu%20DHABI" "" "$TA"
expect 200 "(.data.matches | length) > 0 and (.data.matches | length) < $TOTAL" true
expect 200 '[.data.matches[] | select(.seriesName | test("Abu Dhabi") | not)] | length' 0
req GET "/auctions/$AID/cricbuzz/matches?q=mumbai" "" "$TA"
expect 200 "[.data.matches[].id] | contains([$M1])" true
req GET "/auctions/$AID/cricbuzz/matches?q=zzzz-nothing" "" "$TA"
expect 200 '.data.matches | length' 0

echo "== usage after one call"
req GET "/auctions/$AID/cricbuzz/usage" "" "$TA"
expect 200 '.data.month | startswith("fixture:")' true
expect 200 .data.calls 1
expect 200 .data.quota 3
expect 200 .data.exhausted false

echo "== refresh twice, third is refused before any call"
req GET "/auctions/$AID/cricbuzz/matches?refresh=true" "" "$TA"
expect 200 .data.cached false
req GET "/auctions/$AID/cricbuzz/matches?refresh=true" "" "$TA2"
expect 200 .data.cached false
req GET "/auctions/$AID/cricbuzz/usage" "" "$TA"
expect 200 .data.calls 3
CALLS_BEFORE="$(grep -c 'cricbuzz call' "$SERVER_LOG")"
req GET "/auctions/$AID/cricbuzz/matches?refresh=true" "" "$TA"
expect 503 .error.code QUOTA_EXHAUSTED
expect 503 '.error.message | test("3/3")' true
expect 503 '.error.message | test("resets on 1 ")' true
req GET "/auctions/$AID/cricbuzz/usage" "" "$TA"
expect 200 .data.calls 3
expect 200 .data.exhausted false
[[ "$(grep -c 'cricbuzz call' "$SERVER_LOG")" == "$CALLS_BEFORE" ]]; check "refused refresh made no cricbuzz call" $?

echo "== upstream 429 marks the month exhausted; later refreshes are refused without reading"
server_stop
echo "   restart with quota 200 and a recent.429 marker"
touch "$CB_DIR/recent.429"
server_start CRICBUZZ_FIXTURE_DIR="$CB_DIR" CRICBUZZ_MONTHLY_QUOTA=200
req GET "/auctions/$AID/cricbuzz/matches?refresh=true" "" "$TA"
expect 503 .error.code QUOTA_EXHAUSTED
expect 503 '.error.message | test("used up its allowance") and (test("[0-9]+/[0-9]+") | not)' true
req GET "/auctions/$AID/cricbuzz/usage" "" "$TA"
expect 200 .data.exhausted true
rm -f "$CB_DIR/recent.429"
CALLS_BEFORE="$(grep -c 'cricbuzz call' "$SERVER_LOG")"
req GET "/auctions/$AID/cricbuzz/matches?refresh=true" "" "$TA"
expect 503 .error.code QUOTA_EXHAUSTED
[[ "$(grep -c 'cricbuzz call' "$SERVER_LOG")" == "$CALLS_BEFORE" ]]; check "no 'cricbuzz call' line after the marker was removed" $?

echo "== a 200 with nothing remaining keeps the body and closes the month"
server_stop
dbtool del cricbuzz_usage "fixture:$MONTH"
touch "$CB_DIR/recent.remaining0"
server_start CRICBUZZ_FIXTURE_DIR="$CB_DIR" CRICBUZZ_MONTHLY_QUOTA=200
req GET "/auctions/$AID/cricbuzz/matches?refresh=true" "" "$TA"
expect 200 .data.cached false
expect 200 "[.data.matches[].id] | contains([$M1, $M2])" true
req GET "/auctions/$AID/cricbuzz/usage" "" "$TA"
expect 200 .data.exhausted true
expect 200 .data.upstreamRemaining 0
req GET "/auctions/$AID/cricbuzz/matches?refresh=true" "" "$TA"
expect 503 .error.code QUOTA_EXHAUSTED
rm -f "$CB_DIR/recent.remaining0"

echo "== a recent.500 marker is an upstream error (needs a fresh month counter)"
server_stop
dbtool del cricbuzz_usage "fixture:$MONTH"
touch "$CB_DIR/recent.500"
server_start CRICBUZZ_FIXTURE_DIR="$CB_DIR" CRICBUZZ_MONTHLY_QUOTA=200
req GET "/auctions/$AID/cricbuzz/matches?refresh=true" "" "$TA"
expect 502 .error.code UPSTREAM_UNAVAILABLE
rm -f "$CB_DIR/recent.500"

echo "== no fixture dir and no key: NOT_CONFIGURED"
server_stop
server_start
req GET "/auctions/$AID/cricbuzz/matches" "" "$TA"
expect 503 .error.code NOT_CONFIGURED
server_stop

echo "== config validation refuses to start"
server_refuses APP_ENV=production CRICBUZZ_FIXTURE_DIR=x; check "production + CRICBUZZ_FIXTURE_DIR refuses to start" $?
grep -q 'CRICBUZZ_FIXTURE_DIR' "$SERVER_REFUSE_OUT"; check "the config error names CRICBUZZ_FIXTURE_DIR" $?
server_refuses APP_ENV=development SEASON_CRON_SECRET=short; check "SEASON_CRON_SECRET=short refuses to start" $?
grep -q 'SEASON_CRON_SECRET' "$SERVER_REFUSE_OUT"; check "the config error names SEASON_CRON_SECRET" $?
server_refuses APP_ENV=development CRICBUZZ_MONTHLY_QUOTA=0; check "CRICBUZZ_MONTHLY_QUOTA=0 refuses to start" $?
server_refuses APP_ENV=development SEASON_SYNC_EVERY_MINUTES=3; check "SEASON_SYNC_EVERY_MINUTES=3 refuses to start" $?
server_refuses APP_ENV=production SEASON_LEASE_SECONDS=5; check "production + SEASON_LEASE_SECONDS=5 refuses to start" $?
grep -q 'SEASON_LEASE_SECONDS' "$SERVER_REFUSE_OUT"; check "the config error names SEASON_LEASE_SECONDS" $?

echo "== the server log never holds the key"
[[ "$(grep -c 'x-rapidapi-key' "$SERVER_LOG")" == 0 ]]; check "no x-rapidapi-key in the server log" $?
KEYVAL="$(sed -n 's/^CRICBUZZ_API_KEY=//p' "$ROOT/.env")"
if [[ -n "$KEYVAL" ]]; then
  [[ "$(printf '%s' "$KEYVAL" | grep -cFf - "$SERVER_LOG")" == 0 ]]; check "the RapidAPI key value is not in the server log" $?
fi
KEYVAL=""

summary
