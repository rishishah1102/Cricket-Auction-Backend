#!/usr/bin/env bash
# Smoke test for Cricbuzz ingestion: preview/apply, player matching traps,
# manual-wins, mapping fixes, scorecard corrections, in-progress matches,
# quota and concurrent applies, entirely offline (fixture mode). Manages its
# own server on $SMOKE_PORT (default 8093).
#
#   SMOKE_PORT=8097 scripts/smoke/season_ingest.sh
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
M3=990001 # a made-up match that is always in progress
cp "$CB_DIR/scorecard-164401.inprogress.json" "$CB_DIR/scorecard-$M3.json"

iso() { date -u -d "$1" +%Y-%m-%dT%H:%M:%SZ; }

echo "== reset this month's fixture counter and the cached scorecards"
MONTH="$(date -u +%Y-%m)"
dbtool del cricbuzz_usage "fixture:$MONTH"
for m in 164401 164681 "$M3"; do dbtool del cricbuzz_scorecards "fixture:$m"; done

server_start CRICBUZZ_FIXTURE_DIR="$CB_DIR" CRICBUZZ_MONTHLY_QUOTA=1000
# shellcheck source=season_fixture.sh
source ./season_fixture.sh

PLAYERS="$CB_SRC/players.json"
EXP1="$CB_SRC/expected-$M1.json"
EXP2="$CB_SRC/expected-$M2.json"
# exp: the expected points of a preview/fixture row from an expected-*.json
# ($e) by its Cricbuzz name; a bowler-role player gets the duck back.
JQDEF='def bowlers: [$p[0][] | select(.role == "bowler") | .name];
def exp($e): . as $r | ([$e[] | select(.name == $r.cricbuzzName)][0]) as $x
  | if $x == null then null else $x.points + (if ($x.duck == true and (bowlers | index($r.name)) != null) then 2 else 0 end) end;'

usage() { req GET "/auctions/$AID/cricbuzz/usage" "" "$TA" >/dev/null; jq -r .data.calls <<<"$LAST_BODY"; }
cbpoints() { req POST "/auctions/$AID/fixtures/$1/points/cricbuzz${2:+?$2}" "" "${3:-$TA}"; }
fpoints() { req GET "/auctions/$AID/fixtures/$1/points" "" "$TA"; }
standings() { req GET "/auctions/$AID/standings" "" "$TA"; }
tval() { jq -r --arg t "$1" ".data.teams[] | select(.teamId == \$t) | .$2" <<<"$LAST_BODY"; }
# rowpts NAME: a player's points in the last fixture points body.
rowpts() { jq -r --arg n "$1" '.data.points[] | select(.name == $n) | .points' <<<"$LAST_BODY"; }

echo "== rounds, lineups, fixtures (R1 frozen)"
req POST "/auctions/$AID/rounds" "{\"name\":\"Week 1\",\"locksAt\":\"$(iso '+1 hour')\"}" "$TA"
expect 201 .data.number 1
R1="$(jq -r .data.id <<<"$LAST_BODY")"
req PUT "/auctions/$AID/rounds/$R1/lineups/$T1" "{\"playerIds\":$XI1}" "$TO1"
expect 200 .data.frozen false
req PUT "/auctions/$AID/rounds/$R1/lineups/$T2" "{\"playerIds\":$XI2}" "$TO2"
expect 200 .data.frozen false
req POST "/auctions/$AID/fixtures" "{\"roundId\":\"$R1\",\"title\":\"Hyderabad v Mumbai\",\"startsAt\":\"$(iso '+2 hours')\",\"cricbuzzMatchId\":$M1,\"teams\":[\"HYD\",\"MUM\"]}" "$TA"
expect 201 .data.cricbuzzMatchId "$M1"
F1="$(jq -r .data.id <<<"$LAST_BODY")"
req POST "/auctions/$AID/fixtures" "{\"roundId\":\"$R1\",\"title\":\"Delhi v Punjab\",\"startsAt\":\"$(iso '+3 hours')\",\"cricbuzzMatchId\":$M2,\"teams\":[\"DEL\",\"PUN\"]}" "$TA"
expect 201 .data.cricbuzzMatchId "$M2"
F2="$(jq -r .data.id <<<"$LAST_BODY")"
req POST "/auctions/$AID/fixtures" "{\"roundId\":\"$R1\",\"title\":\"No Cricbuzz\",\"startsAt\":\"$(iso '+4 hours')\"}" "$TA"
expect 201 .data.cricbuzzMatchId 0
F0="$(jq -r .data.id <<<"$LAST_BODY")"
req POST "/auctions/$AID/fixtures" "{\"roundId\":\"$R1\",\"title\":\"Still Playing\",\"startsAt\":\"$(iso '+5 hours')\",\"cricbuzzMatchId\":$M3,\"teams\":[\"HYD\",\"MUM\"]}" "$TA"
expect 201 .data.cricbuzzMatchId "$M3"
F3="$(jq -r .data.id <<<"$LAST_BODY")"
dbtool set rounds "$R1" "{\"locksAt\":{\"\$date\":\"$(iso '-1 minute')\"}}" >/dev/null

echo "== authz, fantasy-only, validation"
cbpoints "$F1" "" "$TO1"
expect 403 .error.code FORBIDDEN
cbpoints "$F1" "" "$TV"
expect 403 .error.code FORBIDDEN
req PUT "/auctions/$AID/cricbuzz/mappings" '{"mappings":[]}' "$TO1"
expect 403 .error.code FORBIDDEN
req POST "/auctions/$LAID/fixtures/$F1/points/cricbuzz" "" "$TA"
expect 409 .error.code NOT_FANTASY
req PUT "/auctions/$LAID/cricbuzz/mappings" '{"mappings":[]}' "$TA"
expect 409 .error.code NOT_FANTASY
cbpoints "$F0"
expect 422 .error.fields.cricbuzzMatchId "is not set for this fixture"
cbpoints "$F1" "apply=maybe"
expect 422 .error.fields.apply "must be true or false"
cbpoints 000000000000000000000001
expect 404 .error.code NOT_FOUND

G0="$(goroutines_settled)"
U0="$(usage)"
echo "   usage U0=$U0"

echo "== preview F1 (M1): matching traps, nothing written"
cbpoints "$F1"
expect 200 .data.applied false
PREV1="$LAST_BODY"
check "usage = U0+1" "$([[ "$(usage)" == "$((U0 + 1))" ]]; echo $?)"
LAST_BODY="$PREV1"
expect 200 .data.fromCache false
expect 200 .data.changed true
expect 200 '.data.rows | length' 14
expect 200 '.data.hash | length' 64
expect 200 '.data.quota.calls' "$((U0 + 1))"
ROWS_OK="$(jq --slurpfile e "$EXP1" --slurpfile p "$PLAYERS" "$JQDEF [.data.rows[] | (exp(\$e[0]) == .points)] | all" <<<"$PREV1")"
check "every F1 row equals expected-$M1.json" "$([[ "$ROWS_OK" == true ]]; echo $?)"
expect 200 '.data.rows[] | select(.name == "Surya Yadav") | .match + ":" + .cricbuzzName' "lastName:Suryakumar Yadav"
expect 200 '.data.rows[] | select(.name == "Shiv Dube") | .match + ":" + .cricbuzzName' "exact:Shivam Dube"
expect 200 '.data.unmatched[] | select(.name == "Ved Reddy") | .reason' unmatched
expect 200 '[.data.rows[] | select(.teamId == null)] | length' 0
SURYA_CB="$(jq -r '.data.rows[] | select(.name == "Surya Yadav") | .cricbuzzId' <<<"$PREV1")"
check "Suryakumar has a Cricbuzz id" "$([[ "$SURYA_CB" =~ ^[1-9][0-9]*$ ]]; echo $?)"
N="$(dbtool count player_points "{\"fixtureId\":{\"\$oid\":\"$F1\"}}")"
check "no player_points written by preview ($N)" "$([[ "$N" == 0 ]]; echo $?)"
req GET "/auctions/$AID/players/$P_Surya_Yadav" "" "$TA"
expect 200 .data.cricbuzzId 0
SURYA_VER="$(jq -r .data.version <<<"$LAST_BODY")"

echo "== preview again: cache hit, no call"
cbpoints "$F1"
expect 200 .data.fromCache true
check "usage still U0+1" "$([[ "$(usage)" == "$((U0 + 1))" ]]; echo $?)"

echo "== preview F2 (M2): ambiguous trap, bowler duck"
cbpoints "$F2"
expect 200 '.data.rows | length' 14
PREV2="$LAST_BODY"
ROWS_OK="$(jq --slurpfile e "$EXP2" --slurpfile p "$PLAYERS" "$JQDEF [.data.rows[] | (exp(\$e[0]) == .points)] | all" <<<"$PREV2")"
check "every F2 row equals expected-$M2.json (bowler ducks +2)" "$([[ "$ROWS_OK" == true ]]; echo $?)"
RAJ_EXP="$(jq -r '.[] | select(.name == "Arjun Rajput") | .points' "$EXP2")"
expect 200 '.data.rows[] | select(.name == "Arjun Rajput") | .points' "$((RAJ_EXP + 2))"
expect 200 '.data.unmatched[] | select(.name == "Priyansh Arya") | .reason' ambiguous
expect 200 '.data.unmatched[] | select(.name == "Priyansh Arya") | .candidates | length' 2
expect 200 '.data.unmatched[] | select(.name == "Priyansh Arya") | .candidateNames | sort | join(",")' "Pranav Arya,Priyank Arya"
PRIYANSH_CB="$(jq -r '.data.unmatched[] | select(.name == "Priyansh Arya") | .cricbuzzId' <<<"$PREV2")"
check "usage = U0+2" "$([[ "$(usage)" == "$((U0 + 2))" ]]; echo $?)"

echo "== apply F1: standings from expected points"
cbpoints "$F1" "apply=true&hash=0000"
expect 409 .error.code PREVIEW_STALE
PREV1_HASH="$(jq -r .data.hash <<<"$PREV1")"
cbpoints "$F1" "apply=true&hash=$PREV1_HASH"
expect 200 .data.applied true
expect 200 .data.fixture.status scored
expect 200 .data.fixture.source cricbuzz
expect 200 .data.changed true
check "apply used the cache (usage U0+2)" "$([[ "$(usage)" == "$((U0 + 2))" ]]; echo $?)"
WANT_EARNED="$(jq --slurpfile e "$EXP1" --slurpfile p "$PLAYERS" --argjson xi "$XI1" "$JQDEF [.data.rows[] | select(.playerId as \$id | \$xi | index(\$id)) | exp(\$e[0])] | add" <<<"$PREV1")"
WANT_TOTAL="$(jq --slurpfile e "$EXP1" --slurpfile p "$PLAYERS" "$JQDEF [.data.rows[] | exp(\$e[0])] | add" <<<"$PREV1")"
standings
expect 200 "$(printf '.data.teams[] | select(.teamId == "%s") | .earned' "$T1")" "$WANT_EARNED"
expect 200 "$(printf '.data.teams[] | select(.teamId == "%s") | .total' "$T1")" "$WANT_TOTAL"
expect 200 "$(printf '.data.teams[] | select(.teamId == "%s") | .total' "$T2")" 0
req GET "/auctions/$AID/players/$P_Surya_Yadav" "" "$TA"
expect 200 .data.cricbuzzId "$SURYA_CB"
expect 200 .data.version "$SURYA_VER"
fpoints "$F1"
expect 200 '.data.points | length' 14
expect 200 '.data.fixture.unmatched[] | select(.name == "Ved Reddy") | .reason' unmatched
req GET "/auctions/$AID/hub" "" "$TA"
expect 200 "[.data.activity[] | select(.type == \"points.synced\" and .data.fixture == \"Hyderabad v Mumbai\" and .data.trigger == \"admin\" and .data.matched == 14)] | length >= 1" true

echo "== manual wins over cricbuzz rows"
SHARDUL_EXP="$(jq -r '.[] | select(.name == "Shardul Thakur") | .points' "$EXP1")"
req PUT "/auctions/$AID/fixtures/$F1/points" "{\"points\":[{\"playerId\":\"$P_Shardul_Thakur\",\"points\":77}]}" "$TA"
expect 200 .data.fixture.source mixed
cbpoints "$F1" "apply=true"
expect 200 '.data.rows[] | select(.name == "Shardul Thakur") | .manual' true
fpoints "$F1"
expect 200 '.data.points[] | select(.name == "Shardul Thakur") | (.points | tostring) + ":" + .source' "77:manual"
expect 200 .data.fixture.source mixed
cbpoints "$F1" "apply=true&overwriteManual=true"
expect 200 '.data.rows[] | select(.name == "Shardul Thakur") | .manual' false
fpoints "$F1"
expect 200 '.data.points[] | select(.name == "Shardul Thakur") | (.points | tostring) + ":" + .source' "$SHARDUL_EXP:cricbuzz"
expect 200 .data.fixture.source cricbuzz

echo "== a deleted cricbuzz row comes back on re-apply"
req PUT "/auctions/$AID/fixtures/$F1/points" "{\"points\":[{\"playerId\":\"$P_Shardul_Thakur\",\"points\":null}]}" "$TA"
expect 200 '[.data.points[] | select(.name == "Shardul Thakur")] | length' 0
cbpoints "$F1" "apply=true"
fpoints "$F1"
expect 200 '.data.points[] | select(.name == "Shardul Thakur") | .points' "$SHARDUL_EXP"

echo "== apply F2, then fix the ambiguous name with a mapping"
cbpoints "$F2" "apply=true"
expect 200 .data.applied true
U2="$(usage)"
req PUT "/auctions/$AID/cricbuzz/mappings" '{"mappings":[]}' "$TA"
expect 422 .error.fields.mappings "needs at least one mapping"
req PUT "/auctions/$AID/cricbuzz/mappings" '{"mappings":[{"playerId":"nope","cricbuzzId":5}]}' "$TA"
expect 422 '.error.fields["mappings.0.playerId"]' "is not a valid id"
req PUT "/auctions/$AID/cricbuzz/mappings" "{\"mappings\":[{\"playerId\":\"$P_Priyank_Arya\",\"cricbuzzId\":0}]}" "$TA"
expect 422 '.error.fields["mappings.0.cricbuzzId"]' "must be a positive whole number"
req PUT "/auctions/$AID/cricbuzz/mappings" "{\"mappings\":[{\"playerId\":\"000000000000000000000001\",\"cricbuzzId\":5}]}" "$TA"
expect 422 '.error.fields["mappings.0.playerId"]' "is not a player of this auction"
req PUT "/auctions/$AID/cricbuzz/mappings" "{\"mappings\":[{\"playerId\":\"$P_Priyank_Arya\",\"cricbuzzId\":$PRIYANSH_CB}]}" "$TA"
expect 200 '.data.reapplied | join(",")' "$F2"
expect 200 '.data.skipped | length' 0
PRIYANSH_EXP="$(jq -r '.[] | select(.name == "Priyansh Arya") | .points' "$EXP2")"
fpoints "$F2"
expect 200 '.data.points[] | select(.name == "Priyank Arya") | .points' "$PRIYANSH_EXP"
expect 200 '[.data.fixture.unmatched[] | select(.name == "Priyansh Arya")] | length' 0
check "mapping re-apply made no Cricbuzz call" "$([[ "$(usage)" == "$U2" ]]; echo $?)"
req GET "/auctions/$AID/hub" "" "$TA"
expect 200 '[.data.activity[] | select(.type == "cricbuzz.mapped" and .data.count == 1)] | length >= 1' true
expect 200 '[.data.activity[] | select(.type == "points.synced" and .data.trigger == "mapping")] | length >= 1' true

echo "== mapping conflicts"
req PUT "/auctions/$AID/cricbuzz/mappings" "{\"mappings\":[{\"playerId\":\"$P_Pranav_Arya\",\"cricbuzzId\":$PRIYANSH_CB}]}" "$TA"
expect 409 .error.code MAPPING_CONFLICT
expect 409 .error.message "Priyank Arya is already mapped to that Cricbuzz player."
req GET "/auctions/$AID/players/$P_Pranav_Arya" "" "$TA"
VER="$(jq -r .data.version <<<"$LAST_BODY")"
req PATCH "/auctions/$AID/players/$P_Pranav_Arya" "{\"version\":$VER,\"cricbuzzId\":$PRIYANSH_CB}" "$TA"
expect 409 .error.code MAPPING_CONFLICT
req PATCH "/auctions/$AID/players/$P_Pranav_Arya" "{\"version\":$VER,\"cricbuzzId\":-1}" "$TA"
expect 422 .error.code VALIDATION_FAILED
req PATCH "/auctions/$AID/players/$P_Pranav_Arya" "{\"version\":$VER,\"cricbuzzId\":424242}" "$TA"
expect 200 .data.cricbuzzId 424242
req PATCH "/auctions/$AID/players/$P_Pranav_Arya" "{\"version\":$((VER + 1)),\"cricbuzzId\":0}" "$TA"
expect 200 .data.cricbuzzId 0

echo "== correction: v2 scorecard with refresh"
fpoints "$F1"
BEFORE_ROWS="$LAST_BODY"
standings
T1_BEFORE="$(tval "$T1" total)"
U3="$(usage)"
cp "$CB_SRC/scorecard-$M1.v2.json" "$CB_DIR/scorecard-$M1.json"
V2_SURYA="$(cd "$ROOT" && go run scripts/smoke/scorecalc/main.go "$CB_SRC/scorecard-$M1.v2.json" | awk '$1 == "Suryakumar_Yadav" {print $3}')"
V2_SETH="$(cd "$ROOT" && go run scripts/smoke/scorecalc/main.go "$CB_SRC/scorecard-$M1.v2.json" | awk '$1 == "Bhavesh_Seth" {print $3}')"
V2_TANMAY="$(cd "$ROOT" && go run scripts/smoke/scorecalc/main.go "$CB_SRC/scorecard-$M1.v2.json" | awk '$1 == "Tanmay_Agarwal" {print $3}')"
cbpoints "$F1" "apply=true&refresh=true"
expect 200 .data.changed true
expect 200 .data.fromCache false
check "refresh made one call" "$([[ "$(usage)" == "$((U3 + 1))" ]]; echo $?)"
fpoints "$F1"
AFTER_ROWS="$LAST_BODY"
expect 200 '.data.points[] | select(.name == "Surya Yadav") | .points' "$V2_SURYA"
expect 200 '.data.points[] | select(.name == "Bhavesh Seth") | .points' "$V2_SETH"
expect 200 '.data.points[] | select(.name == "Tanmay Agarwal") | .points' "$V2_TANMAY"
OLD_SURYA="$(jq -r '.data.points[] | select(.name == "Surya Yadav") | .points' <<<"$BEFORE_ROWS")"
check "Surya +10 runs = +$((V2_SURYA - OLD_SURYA)) points (10 + milestone/SR)" "$([[ $((V2_SURYA - OLD_SURYA)) -ge 10 ]]; echo $?)"
OLD_SETH_F="$(jq -r '.data.points[] | select(.name == "Bhavesh Seth") | .breakdown.fielding' <<<"$BEFORE_ROWS")"
NEW_SETH_F="$(jq -r '.data.points[] | select(.name == "Bhavesh Seth") | .breakdown.fielding' <<<"$AFTER_ROWS")"
OLD_TAN_F="$(jq -r '.data.points[] | select(.name == "Tanmay Agarwal") | .breakdown.fielding' <<<"$BEFORE_ROWS")"
NEW_TAN_F="$(jq -r '.data.points[] | select(.name == "Tanmay Agarwal") | .breakdown.fielding' <<<"$AFTER_ROWS")"
check "the catch moved Seth $OLD_SETH_F->$NEW_SETH_F, Agarwal $OLD_TAN_F->$NEW_TAN_F" \
  "$([[ $((OLD_SETH_F - NEW_SETH_F)) == 8 && $((NEW_TAN_F - OLD_TAN_F)) == 8 ]]; echo $?)"
DELTA="$(jq -n --argjson a "$AFTER_ROWS" --argjson b "$BEFORE_ROWS" '([$a.data.points[].points] | add) - ([$b.data.points[].points] | add)')"
standings
T1_AFTER="$(tval "$T1" total)"
check "T1 total moved by the row delta ($T1_BEFORE -> $T1_AFTER, rows $DELTA)" "$([[ $((T1_AFTER - T1_BEFORE)) == "$DELTA" ]]; echo $?)"
req GET "/auctions/$AID/hub" "" "$TA"
expect 200 '[.data.activity[] | select(.type == "points.corrected" and .data.fixture == "Hyderabad v Mumbai" and .data.changedPlayers == 3 and (.data.changes | length) == 3 and (.data.changes | map(select(.name == "Surya Yadav")) | length) == 1)] | length >= 1' true
cbpoints "$F1" "apply=true"
expect 200 .data.changed false
fpoints "$F1"
SAME="$(jq -n --argjson a "$AFTER_ROWS" --argjson b "$LAST_BODY" '[$a.data.points[] | [.playerId, .points, .source]] == [$b.data.points[] | [.playerId, .points, .source]]')"
check "re-apply is idempotent" "$([[ "$SAME" == true ]]; echo $?)"
standings
check "T1 total unchanged by re-apply" "$([[ "$(tval "$T1" total)" == "$T1_AFTER" ]]; echo $?)"

echo "== in progress"
U4="$(usage)"
cbpoints "$F3"
expect 409 .error.code MATCH_NOT_COMPLETE
expect 409 .error.message "Match still in progress (Mumbai need 62 runs)."
cbpoints "$F3"
expect 409 .error.code MATCH_NOT_COMPLETE
check "a fresh in-progress card is served from cache (usage +1 only)" "$([[ "$(usage)" == "$((U4 + 1))" ]]; echo $?)"
dbtool set cricbuzz_scorecards "fixture:$M3" "{\"fetchedAt\":{\"\$date\":\"$(iso '-31 minutes')\"}}" >/dev/null
cbpoints "$F3"
expect 409 .error.code MATCH_NOT_COMPLETE
check "a stale in-progress card is re-fetched (usage +2)" "$([[ "$(usage)" == "$((U4 + 2))" ]]; echo $?)"
N="$(dbtool count player_points "{\"fixtureId\":{\"\$oid\":\"$F3\"}}")"
check "no rows for the in-progress fixture ($N)" "$([[ "$N" == 0 ]]; echo $?)"
fpoints "$F2"
F2_ROWS="$(jq -c '[.data.points[] | [.playerId, .points]]' <<<"$LAST_BODY")"
cp "$CB_DIR/scorecard-164401.inprogress.json" "$CB_DIR/scorecard-$M2.json"
dbtool set cricbuzz_scorecards "fixture:$M2" "{\"fetchedAt\":{\"\$date\":\"$(iso '-2 hours')\"}}" >/dev/null
U6="$(usage)"
cbpoints "$F2" "refresh=true"
expect 200 .data.fromCache true
check "the refresh was a real call (usage +1)" "$([[ "$(usage)" == "$((U6 + 1))" ]]; echo $?)"
cbpoints "$F2" "apply=true"
expect 200 .data.fromCache true
fpoints "$F2"
check "F2 rows unchanged; an incomplete refresh keeps the complete cached card" "$([[ "$(jq -c '[.data.points[] | [.playerId, .points]]' <<<"$LAST_BODY")" == "$F2_ROWS" ]]; echo $?)"

echo "== quota exhausted"
G1="$(goroutines_settled)"
[[ "$G1" -le "$((G0 + 1))" ]]; check "goroutines settled $G0 -> $G1" $?
CALLS="$(usage)"
server_stop
server_start CRICBUZZ_FIXTURE_DIR="$CB_DIR" CRICBUZZ_MONTHLY_QUOTA="$CALLS"
cbpoints "$F1" "refresh=true"
expect 503 .error.code QUOTA_EXHAUSTED
cbpoints "$F1" "apply=true"
expect 200 .data.applied true
req PUT "/auctions/$AID/fixtures/$F2/points" "{\"points\":[{\"playerId\":\"$P_Yash_Dhull\",\"points\":5}]}" "$TA"
expect 200 '.data.points[] | select(.name == "Yash Dhull") | .source' manual
check "usage unchanged at the limit" "$([[ "$(usage)" == "$CALLS" ]]; echo $?)"

echo "== not configured (fixture-mode cards are not visible to real mode)"
server_stop
server_start CRICBUZZ_MONTHLY_QUOTA=1000
cbpoints "$F1" "refresh=true"
expect 503 .error.code NOT_CONFIGURED
req PUT "/auctions/$AID/fixtures/$F2/points" "{\"points\":[{\"playerId\":\"$P_Yash_Dhull\",\"points\":6}]}" "$TA"
expect 200 '.data.points[] | select(.name == "Yash Dhull") | .points' 6

echo "== concurrent applies on F1"
server_stop
server_start CRICBUZZ_FIXTURE_DIR="$CB_DIR" CRICBUZZ_MONTHLY_QUOTA=1000 CRICBUZZ_FIXTURE_DELAY_MS=1500
U5="$(usage)"
for i in 1 2; do
  (cbpoints "$F1" "apply=true&refresh=true" >/dev/null; echo "$LAST_STATUS $(jq -r '.error.code // "ok"' <<<"$LAST_BODY")" >"$TMP/par$i") &
  sleep 0.2
done
wait
OUTS="$(cat "$TMP/par1" "$TMP/par2" | sort | tr '\n' ',')"
check "one 200 and one 409 SYNC_IN_PROGRESS ($OUTS)" "$([[ "$OUTS" == "200 ok,409 SYNC_IN_PROGRESS," ]]; echo $?)"
check "one fetch for the pair" "$([[ "$(usage)" == "$((U5 + 1))" ]]; echo $?)"
cbpoints "$F1"
expect 200 .data.applied false

summary
