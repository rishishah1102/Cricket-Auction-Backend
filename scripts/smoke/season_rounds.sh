#!/usr/bin/env bash
# Smoke test for season rounds and fixtures, entirely offline
# (CRICBUZZ_FIXTURE_DIR). It manages its own server on $SMOKE_PORT (default 8093).
#
#   SMOKE_PORT=8097 scripts/smoke/season_rounds.sh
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

MONTH="$(date -u +%Y-%m)"
dbtool del cricbuzz_usage "fixture:$MONTH"
dbtool del cricbuzz_cache "fixture:recent"

iso() { date -u -d "$1" +%Y-%m-%dT%H:%M:%SZ; }

server_start CRICBUZZ_FIXTURE_DIR="$CB_DIR"
# shellcheck source=season_fixture.sh
source ./season_fixture.sh

echo "== NOT_FANTASY, authz"
req GET "/auctions/$LAID/rounds" "" "$TA"
expect 409 .error.code NOT_FANTASY
req GET "/auctions/$LAID/fixtures" "" "$TA"
expect 409 .error.code NOT_FANTASY
req POST "/auctions/$AID/rounds" "{\"name\":\"Week 1\",\"locksAt\":\"$(iso '+1 hour')\"}" "$TO1"
expect 403 .error.code FORBIDDEN
req POST "/auctions/$AID/rounds" "{\"name\":\"Week 1\",\"locksAt\":\"$(iso '+1 hour')\"}" "$TV"
expect 403 .error.code FORBIDDEN
req GET "/auctions/$AID/rounds" "" "$TX"
expect 404 .error.code NOT_FOUND
req GET "/auctions/$AID/rounds"
expect 401

echo "== rounds: create R1..R3, ordering rules"
L1="$(iso '+1 hour')"; L2="$(iso '+8 days')"; L3="$(iso '+15 days')"
req POST "/auctions/$AID/rounds" "{\"name\":\"Week 1\",\"locksAt\":\"$L1\"}" "$TA"
expect 201 .data.number 1
expect 201 .data.status open
expect 201 .data.fixtures 0
R1="$(jq -r .data.id <<<"$LAST_BODY")"
req POST "/auctions/$AID/rounds" "{\"name\":\"Week 2\",\"locksAt\":\"$L2\"}" "$TA2"
expect 201 .data.number 2
R2="$(jq -r .data.id <<<"$LAST_BODY")"
req POST "/auctions/$AID/rounds" "{\"name\":\"Week 3\",\"locksAt\":\"$L3\"}" "$TA"
expect 201 .data.number 3
R3="$(jq -r .data.id <<<"$LAST_BODY")"
req POST "/auctions/$AID/rounds" "{\"name\":\"Week 4\",\"locksAt\":\"$(iso '+10 days')\"}" "$TA"
expect 422 .error.fields.locksAt "must be after round 3 locks"
req POST "/auctions/$AID/rounds" "{\"name\":\"Week 4\",\"locksAt\":\"$L3\"}" "$TA"
expect 422 .error.fields.locksAt "must be after round 3 locks"
req POST "/auctions/$AID/rounds" "{\"name\":\"$(printf 'x%.0s' {1..41})\",\"locksAt\":\"$(iso '+20 days')\"}" "$TA"
expect 422 .error.fields.name "must be 1 to 40 characters"
req PATCH "/auctions/$AID/rounds/$R2" "{\"locksAt\":\"$(iso '+30 minutes')\"}" "$TA"
expect 422 .error.fields.locksAt "must be after round 1 locks"
req PATCH "/auctions/$AID/rounds/$R2" "{\"locksAt\":\"$(iso '+16 days')\"}" "$TA"
expect 422 .error.fields.locksAt "must be before round 3 locks"
req PATCH "/auctions/$AID/rounds/$R2" "{\"name\":\"Week Two\",\"locksAt\":\"$(iso '+9 days')\"}" "$TA"
expect 200 .data.name "Week Two"
req PATCH "/auctions/$AID/rounds/$R2" "{\"locksAt\":\"$L2\"}" "$TA"
expect 200 .data.locksAt "$L2"
req PATCH "/auctions/$AID/rounds/$R2" '{"name":"x"}' "$TO1"
expect 403 .error.code FORBIDDEN
req PATCH "/auctions/$AID/rounds/zzz" '{"name":"x"}' "$TA"
expect 404 .error.code NOT_FOUND

echo "== fixtures: defaults from the recent-matches cache"
req POST "/auctions/$AID/fixtures" "{\"roundId\":\"$R1\",\"startsAt\":\"$(iso '+2 hours')\",\"cricbuzzMatchId\":$M1}" "$TA"
expect 422 .error.fields.title "is required"
req GET "/auctions/$AID/cricbuzz/matches" "" "$TA"
expect 200 .data.cached false
req POST "/auctions/$AID/fixtures" "{\"roundId\":\"$R1\",\"startsAt\":\"$(iso '+2 hours')\",\"cricbuzzMatchId\":$M1}" "$TA"
expect 201 .data.number 1
expect 201 '.data.teams | join("-")' HYD-MUM
expect 201 '.data.title | startswith("HYD v MUM")' true
expect 201 .data.status scheduled
F1="$(jq -r .data.id <<<"$LAST_BODY")"
req POST "/auctions/$AID/fixtures" "{\"roundId\":\"$R1\",\"startsAt\":\"$(iso '+3 hours')\",\"cricbuzzMatchId\":$M2}" "$TA2"
expect 201 .data.number 2
expect 201 '.data.teams | length' 2
F2="$(jq -r .data.id <<<"$LAST_BODY")"
echo "== activity"
req GET "/auctions/$AID/hub" "" "$TA"
expect 200 '[.data.activity[].type] | (index("round.created") != null) and (index("fixture.created") != null)' true
expect 200 '[.data.activity[] | select(.type=="fixture.created")][0].data.title | length > 0' true

req POST "/auctions/$AID/fixtures" "{\"roundId\":\"$R2\",\"title\":\"Early\",\"startsAt\":\"$(iso '+7 days')\"}" "$TA"
expect 422 .error.fields.startsAt "Starts before round 2 locks"
req POST "/auctions/$AID/fixtures" "{\"roundId\":\"$R1\",\"title\":\"Dup\",\"startsAt\":\"$(iso '+4 hours')\",\"cricbuzzMatchId\":$M1}" "$TA"
expect 409 .error.code ALREADY_EXISTS
req POST "/auctions/$AID/fixtures" "{\"roundId\":\"$R1\",\"title\":\"Early\",\"startsAt\":\"$(iso '+10 minutes')\"}" "$TA"
expect 422 .error.fields.startsAt "Starts before round 1 locks"
req POST "/auctions/$AID/fixtures" "{\"roundId\":\"$R1\",\"title\":\"One team\",\"startsAt\":\"$(iso '+4 hours')\",\"teams\":[\"AAA\"]}" "$TA"
expect 422 .error.fields.teams "must be exactly 2 team short names"
req POST "/auctions/$AID/fixtures" "{\"roundId\":\"$R2\",\"title\":\"Manual\",\"startsAt\":\"$(iso '+9 days')\"}" "$TA"
expect 201 .data.cricbuzzMatchId 0
expect 201 '.data.teams | length' 0
F3="$(jq -r .data.id <<<"$LAST_BODY")"
req POST "/auctions/$AID/fixtures" "{\"roundId\":\"$R1\",\"title\":\"X\",\"startsAt\":\"$(iso '+4 hours')\"}" "$TO1"
expect 403 .error.code FORBIDDEN

echo "== fixtures: list, patch, move"
req GET "/auctions/$AID/fixtures" "" "$TO1"
expect 200 '[.data[].number] | join(",")' 1,2,3
req GET "/auctions/$AID/fixtures?roundId=$R1" "" "$TV"
expect 200 '.data | length' 2
req GET "/auctions/$AID/fixtures?roundId=nope" "" "$TA"
expect 422 .error.fields.roundId "is not a valid id"
req GET "/auctions/$AID/rounds" "" "$TO2"
expect 200 '[.data[] | .fixtures] | join(",")' 2,1,0
req PATCH "/auctions/$AID/fixtures/$F3" '{"title":"Manual Two"}' "$TA"
expect 200 .data.title "Manual Two"
req PATCH "/auctions/$AID/fixtures/$F3" "{\"roundId\":\"$R1\"}" "$TA"
expect 200 .data.roundId "$R1"
req PATCH "/auctions/$AID/fixtures/$F3" "{\"startsAt\":\"$(iso '+5 days')\"}" "$TA"
expect 200 .data.roundId "$R1"
req PATCH "/auctions/$AID/fixtures/$F3" "{\"roundId\":\"$R2\"}" "$TA"
expect 422 .error.fields.startsAt "Starts before round 2 locks"
req PATCH "/auctions/$AID/fixtures/$F3" "{\"roundId\":\"$R2\",\"startsAt\":\"$(iso '+9 days')\"}" "$TA"
expect 200 .data.roundId "$R2"
req PATCH "/auctions/$AID/fixtures/$F3" "{\"cricbuzzMatchId\":$M1}" "$TA"
expect 409 .error.code ALREADY_EXISTS
req PATCH "/auctions/$AID/fixtures/$F3" '{"title":"X"}' "$TV"
expect 403 .error.code FORBIDDEN
req PATCH "/auctions/$AID/rounds/$R2" "{\"locksAt\":\"$(iso '+10 days')\"}" "$TA"
expect 422 .error.fields.locksAt "must not be after fixture 3 starts"

echo "== locked is derived from the clock"
dbtool set rounds "$R1" "{\"locksAt\":{\"\$date\":\"$(iso '-1 hour')\"}}" >/dev/null
req GET "/auctions/$AID/rounds" "" "$TA"
expect 200 '[.data[] | .status] | join(",")' locked,open,open

echo "== a locked round's locksAt cannot change"
req PATCH "/auctions/$AID/rounds/$R1" "{\"locksAt\":\"$(iso '+2 hours')\"}" "$TA"
expect 422 .error.fields.locksAt "This round is already locked."
req PATCH "/auctions/$AID/rounds/$R1" '{"name":"Week One"}' "$TA"
expect 200 .data.name "Week One"

echo "== frozen round cannot be pushed into the future"
dbtool set rounds "$R1" "{\"frozenAt\":{\"\$date\":\"$(iso '-30 minutes')\"}}" >/dev/null
req PATCH "/auctions/$AID/rounds/$R1" "{\"locksAt\":\"$(iso '+2 hours')\"}" "$TA"
expect 409 .error.code CONFLICT
expect 409 .error.message "Round already locked; its XIs are frozen."

echo "== deletes"
req DELETE "/auctions/$AID/rounds/$R1" "" "$TA"
expect 409 .error.code CONFLICT
req DELETE "/auctions/$AID/rounds/$R3" "" "$TO1"
expect 403 .error.code FORBIDDEN
req DELETE "/auctions/$AID/rounds/$R3" "" "$TA"
expect 204
req DELETE "/auctions/$AID/rounds/$R3" "" "$TA"
expect 404 .error.code NOT_FOUND
req DELETE "/auctions/$AID/fixtures/$F2" "" "$TA"
expect 204
req GET "/auctions/$AID/fixtures?roundId=$R1" "" "$TA"
expect 200 '.data | length' 1
req POST "/auctions/$AID/rounds" "{\"name\":\"Week 3 again\",\"locksAt\":\"$(iso '+16 days')\"}" "$TA"
expect 201 .data.number 3

echo "== neighbours after a middle-round delete"
req POST "/auctions/$AID/rounds" "{\"name\":\"Week 4\",\"locksAt\":\"$(iso '+17 days')\"}" "$TA"
expect 201 .data.number 4
R4="$(jq -r .data.id <<<"$LAST_BODY")"
req POST "/auctions/$AID/rounds" "{\"name\":\"Week 5\",\"locksAt\":\"$(iso '+18 days')\"}" "$TA"
expect 201 .data.number 5
R5="$(jq -r .data.id <<<"$LAST_BODY")"
req DELETE "/auctions/$AID/rounds/$R4" "" "$TA"
expect 204
req PATCH "/auctions/$AID/rounds/$R5" "{\"locksAt\":\"$(iso '+15 days 12 hours')\"}" "$TA"
expect 422 .error.fields.locksAt "must be after round 3 locks"

echo "== parallel CreateRound keeps the invariants"
for i in 1 2; do
  curl -sS -o "$TMP/par$i.body" -w '%{http_code}' -X POST "$API/auctions/$AID/rounds" -H "Authorization: Bearer $TA" \
    -H 'Content-Type: application/json' --data "{\"name\":\"Par $i\",\"locksAt\":\"$(iso "+$((29 + i)) days")\"}" >"$TMP/par$i.code" &
done
wait
echo "   codes: $(cat "$TMP/par1.code") $(cat "$TMP/par2.code")"
for i in 1 2; do c="$(cat "$TMP/par$i.code")"; [[ "$c" == 201 || "$c" == 409 || "$c" == 422 ]]; check "parallel create $i -> $c is 201/409/422" $?; done
req GET "/auctions/$AID/rounds" "" "$TA"
expect 200 '[.data[].number] | . == (sort | unique)' true
expect 200 '[.data[].locksAt] | . == (sort | unique)' true

echo "== goroutines stay flat across a burst of reads"
G0="$(goroutines_settled)"
for _ in $(seq 1 30); do
  req GET "/auctions/$AID/rounds" "" "$TO1" >/dev/null
  req GET "/auctions/$AID/fixtures" "" "$TV" >/dev/null
done
G1="$(goroutines_settled)"
[[ "$G1" -le "$G0" ]]; check "goroutines settled $G0 -> $G1" $?

summary
