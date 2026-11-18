#!/usr/bin/env bash
# Smoke test for background season sync: admin, cron, lazy and ticker
# triggers, leases, correction re-checks, kill -9 recovery, quota stops,
# upstream errors and goroutine/shutdown hygiene, entirely offline (fixture
# mode). Manages its own server on $SMOKE_PORT (default 8093).
#
#   SMOKE_PORT=8097 scripts/smoke/season_sync.sh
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
trap '[[ -n "${KEEP_LOG:-}" ]] && cp "$SERVER_LOG" "$KEEP_LOG"; server_stop -9; rm -rf "$TMP" "$DBTOOL_BIN" "$SERVER_BIN" "$SERVER_BIN.pid" "$SERVER_REFUSE_OUT" "$WSCLIENT_BIN"' EXIT

CB_DIR="$TMP/cb"
mkdir -p "$CB_DIR"
cp "$ROOT"/scripts/smoke/fixtures/cricbuzz/*.json "$CB_DIR"/
CB_SRC="$ROOT/scripts/smoke/fixtures/cricbuzz"
M1=164401
M2=164681

iso() { date -u -d "$1" +%Y-%m-%dT%H:%M:%SZ; }
now_ms() { echo $(($(date +%s%N) / 1000000)); }
# A random 40-character secret; it is only ever passed through the environment and a header.
SECRET="$(head -c 90 /dev/urandom | base64 -w0 | tr -dc 'A-Za-z0-9' | head -c 40)"

echo "== reset this month's fixture counter and the cached scorecards"
MONTH="$(date -u +%Y-%m)"
dbtool del cricbuzz_usage "fixture:$MONTH"
for m in $M1 $M2; do dbtool del cricbuzz_scorecards "fixture:$m"; done

# Phase A server: no cron secret, no ticker, no delay.
srv() { # srv [ENV...]: restart the server with the common env plus extras
  server_stop
  server_start CRICBUZZ_FIXTURE_DIR="$CB_DIR" CRICBUZZ_MONTHLY_QUOTA=1000 SEASON_SYNC_EVERY_MINUTES=0 "$@"
}
server_start CRICBUZZ_FIXTURE_DIR="$CB_DIR" CRICBUZZ_MONTHLY_QUOTA=1000 SEASON_SYNC_EVERY_MINUTES=0
# shellcheck source=season_fixture.sh
source ./season_fixture.sh

usage() { req GET "/auctions/$AID/cricbuzz/usage" "" "$TA" >/dev/null; jq -r .data.calls <<<"$LAST_BODY"; }
standings() { req GET "/auctions/$AID/standings" "" "$TA" >/dev/null; }
# sig: a comparable signature of the last standings body.
sig() { jq -c '[.data.teams[] | [.teamId, .earned, .benched, .total]] | sort' <<<"$LAST_BODY"; }
ppn() { dbtool count player_points "{\"auctionId\":{\"\$oid\":\"$AID\"}}"; }
admin_sync() { req POST "/auctions/$AID/season/sync" "" "$TA"; }
status() { req GET "/auctions/$AID/season/status" "" "$TA" >/dev/null; }
fixtures() { req GET "/auctions/$AID/fixtures" "" "$TA" >/dev/null; }
# fval FIXTURE_ID FIELD: a field of a fixture in the last fixtures list.
fval() { jq -r --arg f "$1" ".data[] | select(.id == \$f) | .$2" <<<"$LAST_BODY"; }
hub() { req GET "/auctions/$AID/hub" "" "$TA" >/dev/null; }
cron_call() { # cron_call SECRET OUTFILE: prints the status code, body in OUTFILE
  curl -sS -o "$2" -w '%{http_code}' -X POST -H "X-Cron-Secret: $1" "$API/internal/season/sync"
}
wait_idle() { # wait until /season/status says running:false (at most 120 s)
  local i
  for i in $(seq 1 240); do
    status
    [[ "$(jq -r .data.running <<<"$LAST_BODY")" == false ]] && return 0
    sleep 0.5
  done
  return 1
}
reset_cache() { for m in $M1 $M2; do dbtool del cricbuzz_scorecards "fixture:$m" >/dev/null; done; cp "$CB_SRC/scorecard-$M1.json" "$CB_DIR/scorecard-$M1.json"; cp "$CB_SRC/scorecard-$M2.json" "$CB_DIR/scorecard-$M2.json"; }
state_due() { dbtool set season_state "$AID" "{\"nextDueAt\":{\"\$date\":\"$(iso '-1 hour')\"},\"lastSyncAt\":{\"\$date\":\"$(iso '-1 hour')\"}}" >/dev/null; }
# mk_fixtures: (re)creates F1 and F2 (M1, M2) as scheduled matches that started 5 h ago.
mk_fixtures() {
  if [[ -n "${F1:-}" ]]; then
    req DELETE "/auctions/$AID/fixtures/$F1" "" "$TA" >/dev/null
    req DELETE "/auctions/$AID/fixtures/$F2" "" "$TA" >/dev/null
  fi
  req POST "/auctions/$AID/fixtures" "{\"roundId\":\"$R1\",\"title\":\"Hyderabad v Mumbai\",\"startsAt\":\"$(iso '+2 hours')\",\"cricbuzzMatchId\":$M1,\"teams\":[\"HYD\",\"MUM\"]}" "$TA" >/dev/null
  [[ "$LAST_STATUS" == 201 ]] || { echo "FATAL: create F1: $LAST_STATUS $LAST_BODY"; exit 2; }
  F1="$(jq -r .data.id <<<"$LAST_BODY")"
  req POST "/auctions/$AID/fixtures" "{\"roundId\":\"$R1\",\"title\":\"Delhi v Punjab\",\"startsAt\":\"$(iso '+3 hours')\",\"cricbuzzMatchId\":$M2,\"teams\":[\"DEL\",\"PUN\"]}" "$TA" >/dev/null
  [[ "$LAST_STATUS" == 201 ]] || { echo "FATAL: create F2: $LAST_STATUS $LAST_BODY"; exit 2; }
  F2="$(jq -r .data.id <<<"$LAST_BODY")"
  dbtool set fixtures "$F1" "{\"startsAt\":{\"\$date\":\"$(iso '-5 hours')\"}}" >/dev/null
  dbtool set fixtures "$F2" "{\"startsAt\":{\"\$date\":\"$(iso '-4 hours -45 minutes')\"}}" >/dev/null
  state_due
}
prep_due() { mk_fixtures; reset_cache; }

echo "== park other auctions' leftover due fixtures (the cron endpoint is global)"
dbtool setmany fixtures "{\"auctionId\":{\"\$ne\":{\"\$oid\":\"$AID\"}},\"status\":\"scheduled\",\"cricbuzzMatchId\":{\"\$gt\":0},\"syncAttempts\":{\"\$lt\":99}}" '{"syncAttempts":99}'
dbtool setmany fixtures "{\"auctionId\":{\"\$ne\":{\"\$oid\":\"$AID\"}},\"status\":\"scored\",\"rechecked\":false}" '{"rechecked":true}'

echo "== rounds and lineups (R1 locked 6 h ago), no fixtures yet"
req POST "/auctions/$AID/rounds" "{\"name\":\"Week 1\",\"locksAt\":\"$(iso '+1 hour')\"}" "$TA"
expect 201 .data.number 1
R1="$(jq -r .data.id <<<"$LAST_BODY")"
req PUT "/auctions/$AID/rounds/$R1/lineups/$T1" "{\"playerIds\":$XI1}" "$TO1"
expect 200 .data.frozen false
req PUT "/auctions/$AID/rounds/$R1/lineups/$T2" "{\"playerIds\":$XI2}" "$TO2"
expect 200 .data.frozen false
dbtool set rounds "$R1" "{\"locksAt\":{\"\$date\":\"$(iso '-6 hours')\"}}" >/dev/null
F1="" F2=""

echo "== authz and fantasy-only"
admin_sync_as() { req POST "/auctions/$AID/season/sync" "" "$1"; }
admin_sync_as "$TO1"
expect 403 .error.code FORBIDDEN
admin_sync_as "$TV"
expect 403 .error.code FORBIDDEN
req GET "/auctions/$AID/season/status" "" "$TO1"
expect 403 .error.code FORBIDDEN
req POST "/auctions/$LAID/season/sync" "" "$TA"
expect 409 .error.code NOT_FANTASY
req GET "/auctions/$LAID/season/status" "" "$TA"
expect 409 .error.code NOT_FANTASY

echo "== reference: the single-fixture apply of Task 6 on both fixtures"
mk_fixtures
reset_cache
for f in "$F1" "$F2"; do
  req POST "/auctions/$AID/fixtures/$f/points/cricbuzz?apply=true" "" "$TA" >/dev/null
  [[ "$LAST_STATUS" == 200 ]] || { echo "FATAL: reference apply $LAST_STATUS $LAST_BODY"; exit 2; }
done
standings
REF="$(sig)"
REF_N="$(ppn)"
echo "   REF=$REF  player_points=$REF_N"
check "reference has points" "$([[ "$REF_N" -gt 20 ]]; echo $?)"

echo "== admin sync: both fixtures, usage +2, then nothing due"
prep_due
U0="$(usage)"
G0="$(goroutines_settled)"
admin_sync
expect 200 .data.processed 2
expect 200 .data.applied 2
expect 200 .data.corrected 0
expect 200 .data.pending 0
expect 200 .data.remaining 0
expect 200 .data.quotaExhausted false
check "usage +2" "$([[ "$(usage)" == "$((U0 + 2))" ]]; echo $?)"
standings
check "standings equal the single-apply values" "$([[ "$(sig)" == "$REF" ]]; echo $?)"
check "player_points equal the single-run count" "$([[ "$(ppn)" == "$REF_N" ]]; echo $?)"
U1="$(usage)"
admin_sync
expect 200 .data.processed 0
check "usage unchanged by the second sync" "$([[ "$(usage)" == "$U1" ]]; echo $?)"
status
expect 200 .data.lastTrigger admin
expect 200 '.data.lastReport.processed' 0
expect 200 .data.running false
expect 200 '.data.usage.calls' "$U1"
expect 200 '(.data.nextDueAt | length) > 10' true
fixtures
expect 200 "$(printf '[.data[] | select(.id == "%s" or .id == "%s")] | map(.status) | join(",")' "$F1" "$F2")" "scored,scored"
check "F1 recheckAt is about 12 h away" "$([[ "$(fval "$F1" recheckAt)" > "$(iso '+11 hours')" ]]; echo $?)"
hub
expect 200 '[.data.activity[] | select(.type == "points.synced" and .data.trigger == "admin")] | length >= 2' true

echo "== correction re-check: v2 scorecard, one more call, once only"
cp "$CB_SRC/scorecard-$M1.v2.json" "$CB_DIR/scorecard-$M1.json"
# The shared card was first fetched 13 h ago, so the re-check (12 h later) is due.
dbtool set cricbuzz_scorecards "fixture:$M1" "{\"fetchedAt\":{\"\$date\":\"$(iso '-13 hours')\"}}" >/dev/null
dbtool set fixtures "$F1" "{\"recheckAt\":{\"\$date\":\"$(iso '-1 hour')\"},\"lastSyncAt\":{\"\$date\":\"$(iso '-13 hours')\"}}" >/dev/null
U2="$(usage)"
admin_sync
expect 200 .data.processed 1
expect 200 .data.corrected 1
expect 200 .data.applied 0
check "usage +1" "$([[ "$(usage)" == "$((U2 + 1))" ]]; echo $?)"
hub
expect 200 '[.data.activity[] | select(.type == "points.corrected" and .data.trigger == "admin" and .data.changedPlayers == 3)] | length >= 1' true
fixtures
expect 200 "$(printf '.data[] | select(.id == "%s") | .rechecked' "$F1")" true
U3="$(usage)"
admin_sync
expect 200 .data.processed 0
check "no further call" "$([[ "$(usage)" == "$U3" ]]; echo $?)"
echo "-- an unchanged re-check (F2) writes only rechecked:true"
dbtool set cricbuzz_scorecards "fixture:$M2" "{\"fetchedAt\":{\"\$date\":\"$(iso '-13 hours')\"}}" >/dev/null
dbtool set fixtures "$F2" "{\"recheckAt\":{\"\$date\":\"$(iso '-1 hour')\"},\"lastSyncAt\":{\"\$date\":\"$(iso '-13 hours')\"}}" >/dev/null
N_BEFORE="$(ppn)"
admin_sync
expect 200 .data.processed 1
expect 200 .data.corrected 0
expect 200 .data.applied 0
check "usage +1 for the F2 re-check" "$([[ "$(usage)" == "$((U3 + 1))" ]]; echo $?)"
check "player_points unchanged ($N_BEFORE)" "$([[ "$(ppn)" == "$N_BEFORE" ]]; echo $?)"
admin_sync
expect 200 .data.processed 0

echo "== cron endpoint: not registered without a secret"
CODE="$(cron_call "$SECRET" "$TMP/cron.out")"
check "no secret configured -> 404 ($CODE)" "$([[ "$CODE" == 404 ]]; echo $?)"
srv SEASON_CRON_SECRET="$SECRET"
CODE="$(cron_call "wrong-secret-value" "$TMP/cron.out")"
check "wrong secret -> 404 ($CODE)" "$([[ "$CODE" == 404 ]]; echo $?)"
CODE="$(curl -sS -o "$TMP/cron.out" -w '%{http_code}' -X POST "$API/internal/season/sync")"
check "no header -> 404 ($CODE)" "$([[ "$CODE" == 404 ]]; echo $?)"
CODE="$(cron_call "${SECRET:0:39}" "$TMP/cron.out")"
check "a prefix of the secret -> 404 ($CODE)" "$([[ "$CODE" == 404 ]]; echo $?)"
prep_due
U4="$(usage)"
CODE="$(cron_call "$SECRET" "$TMP/cron.out")"
check "right secret -> 200 ($CODE)" "$([[ "$CODE" == 200 ]]; echo $?)"
check "cron report: processed 2, applied 2" "$([[ "$(jq -c '[.data.processed, .data.applied, .data.remaining]' "$TMP/cron.out")" == "[2,2,0]" ]]; echo $?)"
check "usage +2" "$([[ "$(usage)" == "$((U4 + 2))" ]]; echo $?)"
status
expect 200 .data.lastTrigger cron
standings
check "standings equal the reference" "$([[ "$(sig)" == "$REF" ]]; echo $?)"
check "the cron secret never appears in the server log" "$([[ "$(grep -c -F "$SECRET" "$SERVER_LOG")" == 0 ]]; echo $?)"

echo "== lazy sync on read (delay 1500 ms, ticker on)"
srv SEASON_CRON_SECRET="$SECRET" CRICBUZZ_FIXTURE_DELAY_MS=1500 SEASON_SYNC_EVERY_MINUTES=5
prep_due
G0="$(goroutines_settled)"
echo "   G0=$G0"
U5="$(usage)"
T0="$(now_ms)"
req GET "/auctions/$AID/standings" "" "$TV"
T1MS="$(now_ms)"
expect 200 .data.sync.running true
echo "   first read took $((T1MS - T0)) ms (the sync needs several seconds)"
check "the read did not wait for the sync" "$([[ $((T1MS - T0)) -lt 4000 ]]; echo $?)"
for i in $(seq 1 10); do
  curl -sS -o /dev/null -H "Authorization: Bearer $TV" "$API/auctions/$AID/standings" &
  curl -sS -o /dev/null -H "Authorization: Bearer $TO1" "$API/auctions/$AID/standings" &
done
wait
check "the sync finishes" "$(wait_idle; echo $?)"
status
expect 200 .data.lastTrigger lazy
expect 200 .data.lastReport.applied 2
check "30 reads caused exactly 2 Cricbuzz calls (no fan-out)" "$([[ "$(usage)" == "$((U5 + 2))" ]]; echo $?)"
standings
check "standings equal the reference" "$([[ "$(sig)" == "$REF" ]]; echo $?)"
check "player_points equal the single-run count" "$([[ "$(ppn)" == "$REF_N" ]]; echo $?)"
req GET "/auctions/$AID/standings" "" "$TV"
expect 200 .data.sync.running false
G1="$(goroutines_settled)"
[[ "$G1" -le "$((G0 + 1))" ]]; check "goroutines after cycle 1: $G0 -> $G1" $?
echo "-- the 30 minute gate: a fresh sync is not repeated"
dbtool set season_state "$AID" "{\"nextDueAt\":{\"\$date\":\"$(iso '-1 hour')\"}}" >/dev/null
req GET "/auctions/$AID/standings" "" "$TV"
expect 200 .data.sync.running false
echo "-- two more cycles"
for cyc in 2 3; do
  prep_due
  req GET "/auctions/$AID/standings" "" "$TV"
  expect 200 .data.sync.running true
  check "cycle $cyc finishes" "$(wait_idle; echo $?)"
  GC="$(goroutines_settled)"
  eval "GC$cyc=$GC"
  echo "   cycle $cyc: goroutines $GC"
done
check "goroutines after cycle 3 equal cycle 1 ($G1 vs $GC3)" "$([[ "$GC3" == "$G1" || "$GC3" -le "$G1" ]]; echo $?)"
check "goroutines back to G0 (+1 tolerated): $G0 -> $GC3" "$([[ "$GC3" -le "$((G0 + 1))" ]]; echo $?)"

echo "== double sync (delay 1500 ms): 3 admin, 2 cron, 1 read, 1 single-fixture apply"
prep_due
U6="$(usage)"
for i in 1 2 3; do
  curl -sS -o "$TMP/a$i.body" -w '%{http_code}' -X POST -H "Authorization: Bearer $TA" "$API/auctions/$AID/season/sync" >"$TMP/a$i.code" &
  sleep 0.15
done
for i in 1 2; do
  curl -sS -o "$TMP/c$i.body" -w '%{http_code}' -X POST -H "X-Cron-Secret: $SECRET" "$API/internal/season/sync" >"$TMP/c$i.code" &
  sleep 0.15
done
curl -sS -o "$TMP/r.body" -w '%{http_code}' -H "Authorization: Bearer $TV" "$API/auctions/$AID/standings" >"$TMP/r.code" &
curl -sS -o "$TMP/s.body" -w '%{http_code}' -X POST -H "Authorization: Bearer $TA" "$API/auctions/$AID/fixtures/$F1/points/cricbuzz?apply=true" >"$TMP/s.code" &
wait
for i in 1 2 3; do
  C="$(cat "$TMP/a$i.code")"
  OK="$([[ "$C" == 200 && "$(jq -r '.data.processed | type' "$TMP/a$i.body")" == number ]] || [[ "$C" == 202 && "$(jq -r .data.running "$TMP/a$i.body")" == true ]]; echo $?)"
  check "admin $i: Report or running ($C)" "$OK"
done
for i in 1 2; do
  check "cron $i: 200 Report ($(cat "$TMP/c$i.code"))" "$([[ "$(cat "$TMP/c$i.code")" == 200 && "$(jq -r '.data.processed | type' "$TMP/c$i.body")" == number ]]; echo $?)"
done
S="$(cat "$TMP/s.code")"
check "single apply: 200 or 409 SYNC_IN_PROGRESS ($S)" "$([[ "$S" == 200 || ( "$S" == 409 && "$(jq -r .error.code "$TMP/s.body")" == SYNC_IN_PROGRESS ) ]]; echo $?)"
check "the read answered 200 ($(cat "$TMP/r.code"))" "$([[ "$(cat "$TMP/r.code")" == 200 ]]; echo $?)"
check "idle again" "$(wait_idle; echo $?)"
check "each due fixture fetched once (usage +2)" "$([[ "$(usage)" == "$((U6 + 2))" ]]; echo $?)"
standings
check "standings equal the reference" "$([[ "$(sig)" == "$REF" ]]; echo $?)"
check "player_points equal the single-run count" "$([[ "$(ppn)" == "$REF_N" ]]; echo $?)"

echo "== kill -9 mid-sync (lease 5 s, delay 5000 ms), then cron finishes the rest"
srv SEASON_CRON_SECRET="$SECRET" CRICBUZZ_FIXTURE_DELAY_MS=5000 SEASON_LEASE_SECONDS=5
prep_due
U7="$(usage)"
curl -sS -o /dev/null --max-time 120 -X POST -H "Authorization: Bearer $TA" "$API/auctions/$AID/season/sync" &
CURL_PID=$!
HELD=""
# F2 holds its lease and has reserved its call (usage +2) while it waits on the upstream.
for i in $(seq 1 60); do
  if [[ "$(dbtool count fixtures "{\"_id\":{\"\$oid\":\"$F2\"},\"lease\":{\"\$exists\":true}}")" == 1 && "$(usage)" -ge "$((U7 + 2))" ]]; then HELD=1; break; fi
  sleep 0.2
done
kill -9 "$SERVER_PID" 2>/dev/null
check "F2 held its lease when the server was killed" "$([[ -n "$HELD" ]]; echo $?)"
wait "$CURL_PID" 2>/dev/null
SERVER_PID=""
fixtures_after_kill="$(dbtool count fixtures "{\"_id\":{\"\$oid\":\"$F1\"},\"status\":\"scored\"}")"
check "F1 had committed before the kill" "$([[ "$fixtures_after_kill" == 1 ]]; echo $?)"
srv SEASON_CRON_SECRET="$SECRET" SEASON_LEASE_SECONDS=5
sleep 6
CODE="$(cron_call "$SECRET" "$TMP/cron.out")"
check "cron after the lease expired -> 200 ($CODE)" "$([[ "$CODE" == 200 ]]; echo $?)"
check "cron report: processed 1, applied 1 ($(jq -c '[.data.processed, .data.applied]' "$TMP/cron.out"))" "$([[ "$(jq -c '[.data.processed, .data.applied]' "$TMP/cron.out")" == "[1,1]" ]]; echo $?)"
UD="$(( $(usage) - U7 ))"; check "usage = calls made: f1, f2 killed, f2 retry (+3; got +$UD)" "$([[ "$UD" == 3 ]]; echo $?)"
standings
check "standings equal the reference" "$([[ "$(sig)" == "$REF" ]]; echo $?)"
check "player_points equal the single-run count" "$([[ "$(ppn)" == "$REF_N" ]]; echo $?)"

echo "== quota mid-run: one reservation left for two due fixtures"
prep_due
CALLS="$(usage)"
srv SEASON_CRON_SECRET="$SECRET" CRICBUZZ_MONTHLY_QUOTA="$((CALLS + 1))"
admin_sync
expect 200 .data.applied 1
expect 200 .data.quotaExhausted true
expect 200 .data.processed 2
expect 200 '.data.notes | map(select(. == "Cricbuzz monthly limit reached")) | length' 1
fixtures
check "F1 applied" "$([[ "$(fval "$F1" status)" == scored ]]; echo $?)"
check "F2 note says the monthly limit" "$([[ "$(fval "$F2" syncNote)" == "Cricbuzz monthly limit reached" ]]; echo $?)"
check "F2 syncAttempts unchanged (0)" "$([[ "$(fval "$F2" syncAttempts)" == 0 ]]; echo $?)"
check "F2 still scheduled" "$([[ "$(fval "$F2" status)" == scheduled ]]; echo $?)"
check "usage stopped at the quota" "$([[ "$(usage)" == "$((CALLS + 1))" ]]; echo $?)"
N="$(dbtool count player_points "{\"fixtureId\":{\"\$oid\":\"$F2\"}}")"
check "no points rows for F2 ($N)" "$([[ "$N" == 0 ]]; echo $?)"
req GET "/auctions/$AID/standings" "" "$TV"
expect 200 '.data.teams | length' 2

echo "== upstream error: scorecard-$M2.500"
srv SEASON_CRON_SECRET="$SECRET"
prep_due
touch "$CB_DIR/scorecard-$M2.500"
admin_sync
expect 200 .data.processed 2
expect 200 .data.applied 1
expect 200 .data.pending 1
fixtures
check "F1 applied in the same run" "$([[ "$(fval "$F1" status)" == scored ]]; echo $?)"
check "F2 syncAttempts 1" "$([[ "$(fval "$F2" syncAttempts)" == 1 ]]; echo $?)"
check "F2 has a note ($(fval "$F2" syncNote))" "$([[ -n "$(fval "$F2" syncNote)" && "$(fval "$F2" syncNote)" != null ]]; echo $?)"
admin_sync
expect 200 .data.processed 0
echo "-- 5 attempts + 1 run = 6: no longer due"
dbtool set fixtures "$F2" "{\"syncAttempts\":5,\"lastSyncAt\":{\"\$date\":\"$(iso '-1 hour')\"}}" >/dev/null
admin_sync
expect 200 .data.processed 1
fixtures
check "F2 syncAttempts 6" "$([[ "$(fval "$F2" syncAttempts)" == 6 ]]; echo $?)"
dbtool set fixtures "$F2" "{\"lastSyncAt\":{\"\$date\":\"$(iso '-1 hour')\"}}" >/dev/null
admin_sync
expect 200 .data.processed 0
rm -f "$CB_DIR/scorecard-$M2.500"
req POST "/auctions/$AID/fixtures/$F2/points/cricbuzz?apply=true" "" "$TA"
expect 200 .data.applied true
standings
check "standings equal the reference" "$([[ "$(sig)" == "$REF" ]]; echo $?)"

echo "== SIGTERM during a delayed sync: the syncer stops before shutdown completes"
srv SEASON_CRON_SECRET="$SECRET" CRICBUZZ_FIXTURE_DELAY_MS=3000 SEASON_SYNC_EVERY_MINUTES=5
prep_due
curl -sS -o /dev/null --max-time 60 -X POST -H "Authorization: Bearer $TA" "$API/auctions/$AID/season/sync" &
CURL_PID=$!
sleep 1.5
TS="$(now_ms)"
server_stop -TERM
TE="$(now_ms)"
wait "$CURL_PID" 2>/dev/null
echo "   the server stopped $((TE - TS)) ms after SIGTERM"
check "stopped within 10 s" "$([[ $((TE - TS)) -lt 10000 ]]; echo $?)"
L_STOP="$(grep -n 'season sync stopped' "$SERVER_LOG" | tail -n 1 | cut -d: -f1)"
L_DONE="$(grep -n 'shutdown complete' "$SERVER_LOG" | tail -n 1 | cut -d: -f1)"
check "'season sync stopped' (line ${L_STOP:-none}) before 'shutdown complete' (line ${L_DONE:-none})" "$([[ -n "$L_STOP" && -n "$L_DONE" && "$L_STOP" -lt "$L_DONE" ]]; echo $?)"
check "the cron secret never appears in the server log" "$([[ "$(grep -c -F "$SECRET" "$SERVER_LOG")" == 0 ]]; echo $?)"
check "no panic in the server log" "$([[ "$(grep -ci 'panic' "$SERVER_LOG")" == 0 ]]; echo $?)"
echo "-- the interrupted fixture is redone idempotently"
srv SEASON_CRON_SECRET="$SECRET" SEASON_LEASE_SECONDS=5
sleep 1
dbtool set fixtures "$F1" "{\"lease\":null}" >/dev/null
dbtool set fixtures "$F2" "{\"lease\":null}" >/dev/null
CODE="$(cron_call "$SECRET" "$TMP/cron.out")"
check "cron after the restart -> 200 ($CODE)" "$([[ "$CODE" == 200 ]]; echo $?)"
standings
check "standings equal the reference" "$([[ "$(sig)" == "$REF" ]]; echo $?)"
check "player_points equal the single-run count" "$([[ "$(ppn)" == "$REF_N" ]]; echo $?)"

summary
