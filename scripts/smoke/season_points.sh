#!/usr/bin/env bash
# Smoke test for the fantasy points store: manual points, recompute, standings,
# trade credit, fixture move and delete, entirely offline. Manages its own
# server on $SMOKE_PORT (default 8093).
#
#   SMOKE_PORT=8097 scripts/smoke/season_points.sh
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

iso() { date -u -d "$1" +%Y-%m-%dT%H:%M:%SZ; }

server_start CRICBUZZ_FIXTURE_DIR="$CB_DIR"
# shellcheck source=season_fixture.sh
source ./season_fixture.sh

# st FILTER: jq over the last standings body (the team rows are .data.teams[]).
trow() { jq -c --arg t "$1" '.data.teams[] | select(.teamId == $t)' <<<"$LAST_BODY"; }
# tval TEAM FIELD: a team's field in the last standings body.
tval() { trow "$1" | jq -r ".$2"; }
rval() { # rval TEAM ROUND_NUMBER FIELD
  trow "$1" | jq -r --argjson n "$2" ".rounds[] | select(.number == \$n) | .$3"
}
standings() { req GET "/auctions/$AID/standings" "" "${1:-$TA}"; }
nscores() { dbtool count team_round_scores "{\"roundId\":{\"\$oid\":\"$1\"}}"; }

A="$P_Surya_Yadav"           # T1 XI1, batter
B="$P_Tanay_Thyagarajan"     # T1 bench
BENCH0="$P_Tanmay_Agarwal"   # T1 bench, batter, no points
C="$P_Priyank_Arya"          # T2 XI2
B2="$P_Pranav_Arya"          # T2 bench
U="$P_Sahil_Bhaskar"         # unsold
U2="$P_Vihaan_Malhotra"      # unsold
P="$P_Shardul_Thakur"        # T1 XI1 bowler, traded to T2 below
XI2P="$(jq -c --arg out "$P_Arjun_Rajput" --arg in "$P" 'map(if . == $out then $in else . end)' <<<"$XI2")"
XI1S="$(jq -c --arg out "$A" --arg in "$BENCH0" 'map(if . == $out then $in else . end)' <<<"$XI1")"

echo "== rounds, lineups, fixtures"
req POST "/auctions/$AID/rounds" "{\"name\":\"Week 1\",\"locksAt\":\"$(iso '+1 hour')\"}" "$TA"
expect 201 .data.number 1
R1="$(jq -r .data.id <<<"$LAST_BODY")"
req POST "/auctions/$AID/rounds" "{\"name\":\"Week 2\",\"locksAt\":\"$(iso '+8 days')\"}" "$TA"
expect 201 .data.number 2
R2="$(jq -r .data.id <<<"$LAST_BODY")"
req POST "/auctions/$AID/rounds" "{\"name\":\"Week 3\",\"locksAt\":\"$(iso '+15 days')\"}" "$TA"
expect 201 .data.number 3
req PUT "/auctions/$AID/rounds/$R1/lineups/$T1" "{\"playerIds\":$XI1}" "$TO1"
expect 200 .data.frozen false
req PUT "/auctions/$AID/rounds/$R1/lineups/$T2" "{\"playerIds\":$XI2}" "$TO2"
expect 200 .data.frozen false
req POST "/auctions/$AID/fixtures" "{\"roundId\":\"$R1\",\"title\":\"Match One\",\"startsAt\":\"$(iso '+2 hours')\"}" "$TA"
expect 201 .data.number 1
F1="$(jq -r .data.id <<<"$LAST_BODY")"
req POST "/auctions/$AID/fixtures" "{\"roundId\":\"$R1\",\"title\":\"Match Two\",\"startsAt\":\"$(iso '+3 hours')\"}" "$TA"
expect 201 .data.number 2
F2="$(jq -r .data.id <<<"$LAST_BODY")"
req POST "/auctions/$AID/fixtures" "{\"roundId\":\"$R2\",\"title\":\"Match Three\",\"startsAt\":\"$(iso '+9 days')\"}" "$TA"
expect 201 .data.number 3
F3="$(jq -r .data.id <<<"$LAST_BODY")"
dbtool set rounds "$R1" "{\"locksAt\":{\"\$date\":\"$(iso '-1 minute')\"}}" >/dev/null

G0="$(goroutines_settled)"

echo "== authz and fantasy-only"
req PUT "/auctions/$AID/fixtures/$F1/points" "{\"points\":[{\"playerId\":\"$A\",\"points\":50}]}" "$TO1"
expect 403 .error.code FORBIDDEN
req PUT "/auctions/$AID/fixtures/$F1/points" "{\"points\":[{\"playerId\":\"$A\",\"points\":50}]}" "$TV"
expect 403 .error.code FORBIDDEN
req PUT "/auctions/$AID/fixtures/$F1/points" "{\"points\":[{\"playerId\":\"$A\",\"points\":50}]}" "$TX"
expect 404 .error.code NOT_FOUND
standings "$TV"
expect 200 '.data.teams | length' 2
standings "$TX"
expect 404 .error.code NOT_FOUND
req GET "/auctions/$AID/fixtures/$F1/points" "" "$TO2"
expect 200 '.data.points | length' 0
req GET "/auctions/$LAID/standings" "" "$TA"
expect 409 .error.code NOT_FANTASY
req GET "/auctions/$LAID/standings/players" "" "$TA"
expect 409 .error.code NOT_FANTASY

echo "== validation"
req PUT "/auctions/$AID/fixtures/$F1/points" '{"points":[]}' "$TA"
expect 422 .error.code VALIDATION_FAILED
req PUT "/auctions/$AID/fixtures/$F1/points" "{\"points\":[{\"playerId\":\"$A\",\"points\":50},{\"playerId\":\"000000000000000000000001\",\"points\":5}]}" "$TA"
expect 422 '.error.fields["points.1.playerId"]' "is not a player of this auction"
req PUT "/auctions/$AID/fixtures/$F1/points" '{"points":[{"playerId":"nope","points":5}]}' "$TA"
expect 422 '.error.fields["points.0.playerId"]' "is not a valid id"
req PUT "/auctions/$AID/fixtures/$F1/points" "{\"points\":[{\"playerId\":\"$A\",\"points\":1001}]}" "$TA"
expect 422 '.error.fields["points.0.points"]' "must be between -500 and 1000"
req PUT "/auctions/$AID/fixtures/$F1/points" "{\"points\":[{\"playerId\":\"$A\",\"points\":-501}]}" "$TA"
expect 422 '.error.fields["points.0.points"]' "must be between -500 and 1000"
req PUT "/auctions/$AID/fixtures/$F1/points" "{\"points\":[{\"playerId\":\"$A\",\"points\":1.5}]}" "$TA"
expect 422 '.error.fields["points.0.points"]' "must be a whole number"
req PUT "/auctions/$AID/fixtures/$F1/points" "{\"points\":[{\"playerId\":\"$A\"}]}" "$TA"
expect 422 '.error.fields["points.0.points"]' "is required (use null to remove)"
req PUT "/auctions/$AID/fixtures/$F1/points" "{\"points\":[{\"playerId\":\"$A\",\"points\":1},{\"playerId\":\"$A\",\"points\":2}]}" "$TA"
expect 422 '.error.fields["points.1.playerId"]' "appears twice"
LONG="$(printf 'x%.0s' $(seq 1 81))"
req PUT "/auctions/$AID/fixtures/$F1/points" "{\"points\":[{\"playerId\":\"$A\",\"points\":1,\"note\":\"$LONG\"}]}" "$TA"
expect 422 '.error.fields["points.0.note"]' "must be at most 80 characters"
MANY="$(jq -nc --arg a "$A" '{points: [range(0;301) | {playerId: $a, points: 1}]}')"
req PUT "/auctions/$AID/fixtures/$F1/points" "$MANY" "$TA"
expect 422 '.error.fields.points' "at most 300 rows at a time"
req GET "/auctions/$AID/fixtures/$F1/points" "" "$TA"
expect 200 '.data.points | length' 0
expect 200 .data.fixture.status scheduled

echo "== A: first PUT on F1, R1 frozen with XI1 and XI2"
req PUT "/auctions/$AID/fixtures/$F1/points" "{\"points\":[{\"playerId\":\"$A\",\"points\":50},{\"playerId\":\"$B\",\"points\":20},{\"playerId\":\"$C\",\"points\":30,\"note\":\"hand entered\"},{\"playerId\":\"$U\",\"points\":99}]}" "$TA"
expect 200 '.data.points | length' 4
expect 200 '.data.points[0].name' "Sahil Bhaskar"
expect 200 '.data.points[0].teamId' null
expect 200 .data.fixture.status scored
expect 200 .data.fixture.source manual
standings "$TO2"
expect 200 '.data.teams | length' 2
[[ "$(tval "$T1" earned)" == 50 && "$(tval "$T1" benched)" == 20 && "$(tval "$T1" total)" == 70 ]]; check "T1 earned 50 benched 20 total 70" $?
[[ "$(tval "$T2" earned)" == 30 && "$(tval "$T2" benched)" == 0 && "$(tval "$T1" rank)" == 1 && "$(tval "$T2" rank)" == 2 ]]; check "T2 earned 30 benched 0, T1 rank 1, T2 rank 2" $?
[[ "$(rval "$T1" 1 earned)" == 50 && "$(jq '.data.rounds | length' <<<"$LAST_BODY")" == 3 && "$(tval "$T1" rounds | jq length)" == 3 ]]; check "per-round rows for 3 rounds" $?
expect 200 '.data.rounds[0].status' locked
expect 200 '.data.sync.running' false
req GET "/auctions/$AID/standings/players" "" "$TV"
expect 200 '.data[0].name' "Sahil Bhaskar"
expect 200 '.data[0].points' 99
expect 200 '.data[0].teamId' null
expect 200 '.data[0].fixtures' 1
expect 200 '.data | length' 4
expect 200 '.data[1].teamName' "Thunder XI"
req GET "/auctions/$AID/standings/players?teamId=$T1&limit=1" "" "$TV"
expect 200 '.data | length' 1
expect 200 '.data[0].name' "Surya Yadav"
req GET "/auctions/$AID/standings/players?teamId=000000000000000000000001" "" "$TV"
expect 404 .error.code NOT_FOUND
req GET "/auctions/$AID/standings/players?limit=0" "" "$TV"
expect 422 .error.code VALIDATION_FAILED

echo "== idempotent"
req PUT "/auctions/$AID/fixtures/$F1/points" "{\"points\":[{\"playerId\":\"$A\",\"points\":50},{\"playerId\":\"$B\",\"points\":20},{\"playerId\":\"$C\",\"points\":30},{\"playerId\":\"$U\",\"points\":99}]}" "$TA"
expect 200 '.data.points | length' 4
standings
[[ "$(tval "$T1" total)" == 70 && "$(tval "$T2" earned)" == 30 ]]; check "same standings after the same PUT" $?
n="$(nscores "$R1")"
[[ "$n" == 2 ]]; check "2 team_round_scores rows for R1 (got $n)" $?
n="$(dbtool count player_points "{\"fixtureId\":{\"\$oid\":\"$F1\"}}")"
[[ "$n" == 4 ]]; check "4 player_points rows for F1 (got $n)" $?

echo "== null removes, then restores"
req PUT "/auctions/$AID/fixtures/$F1/points" "{\"points\":[{\"playerId\":\"$A\",\"points\":null}]}" "$TA"
expect 200 '.data.points | length' 3
standings
[[ "$(tval "$T1" earned)" == 0 && "$(tval "$T1" benched)" == 20 ]]; check "T1 earned 0 after a=null" $?
req PUT "/auctions/$AID/fixtures/$F1/points" "{\"points\":[{\"playerId\":\"$A\",\"points\":50}]}" "$TA"
expect 200 '.data.points | length' 4
standings
[[ "$(tval "$T1" earned)" == 50 ]]; check "T1 earned 50 again" $?

echo "== second fixture scores the round"
req PUT "/auctions/$AID/fixtures/$F2/points" "{\"points\":[{\"playerId\":\"$U2\",\"points\":7}]}" "$TA"
expect 200 .data.fixture.status scored
standings
expect 200 '.data.rounds[0].status' scored
req GET "/auctions/$AID/rounds" "" "$TA"
expect 200 '.data[0].status' scored

echo "== activity"
req GET "/auctions/$AID/hub" "" "$TA"
expect 200 '[.data.activity[] | select(.type == "points.manual")] | length >= 5' true
expect 200 '[.data.activity[] | select(.type == "points.manual")] | map(select(.data.count == 4 and (.data.changes | length) > 0)) | .[-1].data.changes | map(.name) | sort | join(",")' "Priyank Arya,Sahil Bhaskar,Surya Yadav,Tanay Thyagarajan"
expect 200 '[.data.activity[] | select(.type == "points.manual")] | map(select(.data.count == 1 and .data.changes[0].to == null)) | length >= 1' true

echo "== a new fixture reopens a scored round"
req POST "/auctions/$AID/fixtures" "{\"roundId\":\"$R1\",\"title\":\"Match Four\",\"startsAt\":\"$(iso '+4 hours')\"}" "$TA"
expect 201 .data.number 4
F4="$(jq -r .data.id <<<"$LAST_BODY")"
standings
expect 200 '.data.rounds[0].status' locked
req PUT "/auctions/$AID/fixtures/$F4/points" "{\"points\":[{\"playerId\":\"$U2\",\"points\":1}]}" "$TA"
expect 200 .data.fixture.status scored
standings
expect 200 '.data.rounds[0].status' scored

echo "== ties share a rank"
req PUT "/auctions/$AID/fixtures/$F1/points" "{\"points\":[{\"playerId\":\"$C\",\"points\":50},{\"playerId\":\"$B2\",\"points\":20}]}" "$TA"
expect 200 '.data.points | length' 5
standings
[[ "$(tval "$T1" earned)" == 50 && "$(tval "$T2" earned)" == 50 && "$(tval "$T1" benched)" == 20 && "$(tval "$T2" benched)" == 20 ]]; check "T1 and T2 both 50 earned, 20 benched" $?
[[ "$(tval "$T1" rank)" == 1 && "$(tval "$T2" rank)" == 1 ]]; check "both rank 1" $?
[[ "$(jq -r '.data.teams[0].name' <<<"$LAST_BODY")" == "Royal Strikers" ]]; check "tie broken by name (Royal before Thunder)" $?

echo "== admin lineup change after the freeze"
req PUT "/auctions/$AID/rounds/$R1/lineups/$T1" "{\"playerIds\":$XI1S}" "$TA"
expect 200 .data.frozen true
standings
[[ "$(tval "$T1" earned)" == 0 && "$(tval "$T1" benched)" == 70 && "$(tval "$T1" total)" == 70 ]]; check "T1 earned 0 benched 70 total 70 after swapping a out" $?
[[ "$(tval "$T2" rank)" == 1 && "$(tval "$T1" rank)" == 2 ]]; check "T2 now ahead" $?
req PUT "/auctions/$AID/rounds/$R1/lineups/$T1" "{\"playerIds\":$XI1}" "$TA"
expect 200 .data.frozen true
standings
[[ "$(tval "$T1" earned)" == 50 && "$(tval "$T1" benched)" == 20 ]]; check "XI restored, T1 earned 50 again" $?

echo "== trade credit: P released after R1 froze"
req PUT "/auctions/$AID/fixtures/$F1/points" "{\"points\":[{\"playerId\":\"$P\",\"points\":10}]}" "$TA"
expect 200 '.data.points | length' 6
req POST "/auctions/$AID/players/$P/release" "" "$TA"
expect 200 .data.status upcoming
dbtool set players "$P" "{\"status\":\"sold\",\"sale\":{\"teamId\":{\"\$oid\":\"$T2\"},\"price\":2000,\"lotId\":{\"\$oid\":\"000000000000000000000000\"},\"soldAt\":{\"\$date\":\"2026-01-01T00:00:00Z\"}}}" >/dev/null
dbtool inc teams "$T2" '{"squad.count":1,"squad.bowl":1,"purse.spent":2000}' >/dev/null
standings
[[ "$(rval "$T1" 1 earned)" == 60 && "$(rval "$T2" 1 earned)" == 50 ]]; check "P's F1 points still count for T1's frozen R1 XI (60 vs 50)" $?
req PUT "/auctions/$AID/rounds/$R2/lineups/$T2" "{\"playerIds\":$XI2P}" "$TO2"
expect 200 .data.carriedFrom 0
req PUT "/auctions/$AID/fixtures/$F3/points" "{\"points\":[{\"playerId\":\"$P\",\"points\":40}]}" "$TA"
expect 200 .data.fixture.source manual
dbtool set rounds "$R2" "{\"locksAt\":{\"\$date\":\"$(iso '-1 minute')\"}}" >/dev/null
standings
[[ "$(rval "$T2" 2 earned)" == 40 && "$(rval "$T1" 2 earned)" == 0 && "$(rval "$T1" 1 earned)" == 60 ]]; check "P's R2 points count for T2 (40), T1 R2 0, T1 R1 60" $?
[[ "$(tval "$T2" earned)" == 90 && "$(tval "$T2" rank)" == 1 && "$(tval "$T1" rank)" == 2 ]]; check "T2 earned 90 leads" $?
n="$(nscores "$R2")"
[[ "$n" == 2 ]]; check "2 score rows for R2 (got $n)" $?

echo "== move F3 to R1 recomputes both rounds"
req PATCH "/auctions/$AID/fixtures/$F3" "{\"roundId\":\"$R1\"}" "$TA"
expect 200 .data.status scored
standings
[[ "$(rval "$T2" 2 earned)" == 0 && "$(rval "$T2" 2 total)" == 0 ]]; check "R2 back to 0" $?
[[ "$(rval "$T1" 1 earned)" == 100 && "$(rval "$T2" 1 earned)" == 50 ]]; check "R1 gains P's 40 for T1's frozen XI (100 vs 50)" $?

echo "== delete F3"
req DELETE "/auctions/$AID/fixtures/$F3" "" "$TA"
expect 204
req GET "/auctions/$AID/fixtures/$F3/points" "" "$TA"
expect 404 .error.code NOT_FOUND
n="$(dbtool count player_points "{\"fixtureId\":{\"\$oid\":\"$F3\"}}")"
[[ "$n" == 0 ]]; check "F3 points rows gone (got $n)" $?
standings
[[ "$(rval "$T1" 1 earned)" == 60 && "$(rval "$T2" 1 earned)" == 50 && "$(rval "$T2" 2 earned)" == 0 ]]; check "standings back to before F3 (60/50, R2 0)" $?

echo "== response time"
for _ in 1 2 3; do standings >/dev/null; req GET "/auctions/$AID/rounds" "" "$TA" >/dev/null; done
MS="$(grep 'standings"' "$SERVER_LOG" | grep -v players | grep -oE 'durationMs"?[:=] ?[0-9.]+' | grep -oE '[0-9.]+$' | tail -n 1)"
BASEMS="$(grep 'auctionId/rounds"' "$SERVER_LOG" | grep '"GET"' | grep -oE 'durationMs"?[:=] ?[0-9.]+' | grep -oE '[0-9.]+$' | tail -n 1)"
echo "   last GET /standings durationMs: ${MS:-?} (GET /rounds, one query, took ${BASEMS:-?}; Atlas round trips dominate)"
[[ -n "$MS" ]]; check "standings duration logged (${MS:-none} ms; brief target < 80 ms locally)" $?

echo "== goroutines stay flat"
G1="$(goroutines_settled)"
[[ "$G1" -le "$((G0 + 1))" ]]; check "goroutines settled $G0 -> $G1" $?

summary
