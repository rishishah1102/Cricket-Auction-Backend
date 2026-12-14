#!/usr/bin/env bash
# Smoke test for the weekly XI: validation, deadline, carry-forward, freeze,
# trades and the lock race, entirely offline. Manages its own server on
# $SMOKE_PORT (default 8093).
#
#   SMOKE_PORT=8097 scripts/smoke/season_lineup.sh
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
iso_ms() { date -u -d "@$(awk "BEGIN{printf \"%.3f\", $1/1000}")" +%Y-%m-%dT%H:%M:%S.%3NZ; }
now_ms() { date +%s%3N; }
sleep_until_ms() { # sleep_until_ms EPOCH_MS
  local d=$(($1 - $(now_ms)))
  ((d > 0)) && sleep "$(awk "BEGIN{print $d/1000}")"
  return 0
}
# xi_is TEAM_ID XI_JSON: the team's effective XI in the last response equals XI_JSON.
xi_is() {
  jq -e --arg t "$1" --argjson xi "$2" '[.data[] | select(.teamId == $t) | .playerIds | sort] == [$xi | sort]' <<<"$LAST_BODY" >/dev/null
}
entry() { jq -c --arg t "$1" '.data[] | select(.teamId == $t)' <<<"$LAST_BODY"; }

server_start CRICBUZZ_FIXTURE_DIR="$CB_DIR"
# shellcheck source=season_fixture.sh
source ./season_fixture.sh

# Second valid XI for T1 (swaps Surya Yadav for Angkrish Raghuvanshi's pair).
XI1B="$(xi 0 14 "Tanay Thyagarajan" "Chama V Milind" "Surya Yadav")"
# T2's XI with Arjun Rajput swapped for Shardul Thakur (T1's bowler, re-sold to T2 below).
XI2P="$(jq -c --arg out "$P_Arjun_Rajput" --arg in "$P_Shardul_Thakur" 'map(if . == $out then $in else . end)' <<<"$XI2")"
P="$P_Shardul_Thakur"

echo "== rounds: R1 locks soon, R2 and R3 later"
LOCK1_MS=$(($(now_ms) + 75000))
LOCK1="$(iso_ms "$LOCK1_MS")"
req POST "/auctions/$AID/rounds" "{\"name\":\"Week 1\",\"locksAt\":\"$LOCK1\"}" "$TA"
expect 201 .data.number 1
R1="$(jq -r .data.id <<<"$LAST_BODY")"
req POST "/auctions/$AID/rounds" "{\"name\":\"Week 2\",\"locksAt\":\"$(iso '+8 days')\"}" "$TA"
expect 201 .data.number 2
R2="$(jq -r .data.id <<<"$LAST_BODY")"
req POST "/auctions/$AID/rounds" "{\"name\":\"Week 3\",\"locksAt\":\"$(iso '+15 days')\"}" "$TA"
expect 201 .data.number 3
R3="$(jq -r .data.id <<<"$LAST_BODY")"

G0="$(goroutines_settled)"

echo "== validation"
SHORT="$(jq -c '.[:10]' <<<"$XI1")"
req PUT "/auctions/$AID/rounds/$R1/lineups/$T1" "{\"playerIds\":$SHORT}" "$TO1"
expect 422 .error.code LINEUP_INVALID
expect 422 .error.fields.playerIds "Pick exactly 11 players"
FOREIGN="$(jq -c --arg p "$P_Priyank_Arya" '.[:10] + [$p]' <<<"$XI1")"
req PUT "/auctions/$AID/rounds/$R1/lineups/$T1" "{\"playerIds\":$FOREIGN}" "$TO1"
expect 422 .error.code LINEUP_INVALID
expect 422 .error.fields.playerIds "Priyank Arya is not in your squad"
DUP="$(jq -c '.[:10] + [.[0]]' <<<"$XI1")"
req PUT "/auctions/$AID/rounds/$R1/lineups/$T1" "{\"playerIds\":$DUP}" "$TO1"
expect 422 .error.fields.playerIds "Duplicate player"
req PUT "/auctions/$AID/rounds/$R1/lineups/$T1" '{"playerIds":["nope"]}' "$TO1"
expect 422 .error.fields.playerIds "contains an invalid id"
# Turn the two keepers into bowlers so a bad 11 with 1 batter, 5 overseas and 0 keepers exists.
dbtool set players "$P_Hardik_Tamore" '{"role":"bowler"}' >/dev/null
dbtool set players "$P_Bhavesh_Seth" '{"role":"bowler"}' >/dev/null
BAD="$(jq -nc --arg a "$P_Tanay_Thyagarajan" --arg b "$P_Musheer_Khan" --arg c "$P_Shiv_Dube" --arg d "$P_Pranav_Varma" \
  --arg e "$P_Chama_V_Milind" --arg f "$P_Shardul_Thakur" --arg g "$P_Tushar_Deshpande" --arg h "$P_Sairaj_Patil" \
  --arg i "$P_Ajay_Dev_Goud" --arg j "$P_Hardik_Tamore" --arg k "$P_Bhavesh_Seth" '[$a,$b,$c,$d,$e,$f,$g,$h,$i,$j,$k]')"
req PUT "/auctions/$AID/rounds/$R1/lineups/$T1" "{\"playerIds\":$BAD}" "$TO1"
expect 422 .error.code LINEUP_INVALID
expect 422 '.error.fields | keys | join(",")' "batters,keepers,overseas"
expect 422 .error.fields.batters "Need at least 2 batters (have 1)"
expect 422 .error.fields.overseas "At most 4 overseas (have 5)"
dbtool set players "$P_Hardik_Tamore" '{"role":"keeper"}' >/dev/null
dbtool set players "$P_Bhavesh_Seth" '{"role":"keeper"}' >/dev/null
T0="$(now_ms)"
req PUT "/auctions/$AID/rounds/$R1/lineups/$T1" "{\"playerIds\":$XI1}" "$TO1"
expect 200 .data.frozen false
expect 200 .data.carriedFrom 0
# A save reads the round about 30% into its latency; Atlas round trips can be
# slow, so every timing below is aimed at that moment, not at the request start.
LAT=$(($(now_ms) - T0))
CHK=$((LAT * 3 / 10))
echo "   save latency ${LAT} ms, round check at about ${CHK} ms"

echo "== authz"
req PUT "/auctions/$AID/rounds/$R1/lineups/$T2" "{\"playerIds\":$XI2}" "$TO1"
expect 403 .error.code FORBIDDEN
req PUT "/auctions/$AID/rounds/$R1/lineups/$T1" "{\"playerIds\":$XI1}" "$TV"
expect 403 .error.code FORBIDDEN
req PUT "/auctions/$AID/rounds/$R1/lineups/$T2" "{\"playerIds\":$XI2}" "$TA"
expect 200 .data.frozen false
req PUT "/auctions/$AID/rounds/$R1/lineups/$T1" "{\"playerIds\":$XI1}" "$TX"
expect 404 .error.code NOT_FOUND

echo "== visibility before lock"
req GET "/auctions/$AID/rounds/$R1/lineups" "" "$TO2"
expect 200 '.data | length' 2
[[ "$(entry "$T1" | jq .hidden)" == true && "$(entry "$T1" | jq '.playerIds | length')" == 0 ]]; check "O2 sees T1 hidden" $?
[[ "$(entry "$T2" | jq .hidden)" == false ]] && xi_is "$T2" "$XI2"; check "O2 sees own T2 XI" $?
req GET "/auctions/$AID/rounds/$R1/lineups" "" "$TA"
xi_is "$T1" "$XI1"; check "A sees T1 XI" $?
req GET "/auctions/$AID/rounds/$R1/lineups" "" "$TO1"
xi_is "$T1" "$XI1" && [[ "$(entry "$T2" | jq .hidden)" == true ]]; check "O1 sees own XI, T2 hidden" $?
req GET "/auctions/$AID/rounds/$R1/lineups" "" "$TV"
[[ "$(entry "$T1" | jq .hidden)" == true ]]; check "viewer sees hidden before lock" $?
[[ "$(entry "$T1" | jq .valid)" == false ]] || true

echo "== deadline"
sleep_until_ms $((LOCK1_MS - CHK - 1000))
req PUT "/auctions/$AID/rounds/$R1/lineups/$T1" "{\"playerIds\":$XI1B}" "$TO1"
expect 200 .data.frozen false
sleep_until_ms $((LOCK1_MS + 300))
req PUT "/auctions/$AID/rounds/$R1/lineups/$T1" "{\"playerIds\":$XI1}" "$TO1"
expect 409 .error.code ROUND_LOCKED
expect 409 '.error.message | contains("Pick your XI for round 2")' true
req GET "/auctions/$AID/rounds/$R1/lineups" "" "$TO2"
expect 200 '.data[0].frozen' true
xi_is "$T1" "$XI1B"; check "after lock O2 sees T1's last saved XI (XI1B), frozen" $?
[[ "$(entry "$T1" | jq .hidden)" == false && "$(entry "$T1" | jq .valid)" == true ]]; check "T1 visible and valid after lock" $?
req PUT "/auctions/$AID/rounds/$R1/lineups/$T1" "{\"playerIds\":$XI1}" "$TA"
expect 200 .data.frozen true
req GET "/auctions/$AID/rounds/$R1/lineups" "" "$TA"
xi_is "$T1" "$XI1"; check "admin rewrote the frozen XI" $?
req PUT "/auctions/$AID/rounds/$R1/lineups/$T1" "{\"playerIds\":$SHORT}" "$TA"
expect 422 .error.code LINEUP_INVALID
req PUT "/auctions/$AID/rounds/$R1/lineups/$T1" "{\"playerIds\":$FOREIGN}" "$TA"
expect 422 .error.fields.playerIds "Priyank Arya is not in your squad"

echo "== race: R4 locks while five parallel saves land around it"
req POST "/auctions/$AID/rounds" "{\"name\":\"Week 4\",\"locksAt\":\"$(iso '+16 days')\"}" "$TA"
expect 201 .data.number 4
R4="$(jq -r .data.id <<<"$LAST_BODY")"
# Lock order is enforced by the API, so pull R4's lock forward directly.
LOCK4_MS=$(($(now_ms) + 16000))
dbtool set rounds "$R4" "{\"locksAt\":{\"\$date\":\"$(iso_ms "$LOCK4_MS")\"}}" >/dev/null
echo "   R4 locks at $(iso_ms "$LOCK4_MS"); now $(iso_ms "$(now_ms)")"
fire() { # fire OFFSET_MS FILE XI
  local at=$((LOCK4_MS + $1)) file="$2" body="{\"playerIds\":$3}"
  (
    sleep_until_ms "$at"
    echo "$(($(now_ms) - LOCK4_MS))" >"$file.start"
    curl -sS -X PUT -o "$file.body" -w '%{http_code}' -H 'Content-Type: application/json' -H "Authorization: Bearer $TO1" \
      --data "$body" "$API/auctions/$AID/rounds/$R4/lineups/$T1" >"$file.code"
    echo "$(($(now_ms) - LOCK4_MS))" >"$file.end"
  ) &
}
i=0
for off in -5000 -3500 -2000 -800 400; do
  i=$((i + 1))
  if ((i % 2)); then fire "$off" "$TMP/race$i" "$XI1"; else fire "$off" "$TMP/race$i" "$XI1B"; fi
done
wait
LAST_AT=""; LAST_XI=""; N200=0
for i in 1 2 3 4 5; do
  c="$(cat "$TMP/race$i.code")"
  echo "   race $i (start $(cat "$TMP/race$i.start") end $(cat "$TMP/race$i.end") ms vs lock) -> $c $(jq -c . "$TMP/race$i.body" | cut -c1-120)"
  if [[ "$c" == 200 ]]; then
    N200=$((N200 + 1))
    at="$(jq -r .data.updatedAt "$TMP/race$i.body")"
    if [[ "$at" > "$LAST_AT" ]]; then LAST_AT="$at"; LAST_XI="$(jq -c .data.playerIds "$TMP/race$i.body")"; fi
  else
    [[ "$c" == 409 && "$(jq -r .error.code "$TMP/race$i.body")" == ROUND_LOCKED ]]; check "race $i rejected as ROUND_LOCKED" $?
  fi
done
[[ "$N200" -ge 1 ]]; check "at least one race save succeeded ($N200)" $?
req GET "/auctions/$AID/rounds/$R4/lineups" "" "$TA"
expect 200 '.data[] | select(.teamId == "'"$T1"'") | .frozen' true
xi_is "$T1" "$LAST_XI"; check "frozen R4 XI equals the last accepted save" $?
n="$(dbtool count lineups "{\"roundId\":{\"\$oid\":\"$R4\"},\"teamId\":{\"\$oid\":\"$T1\"}}")"
[[ "$n" == 1 ]]; check "one R4 lineup doc for T1 (got $n)" $?

echo "== carry-forward"
req GET "/auctions/$AID/rounds/$R2/lineups" "" "$TA"
expect 200 '.data | length' 2
[[ "$(entry "$T1" | jq .carriedFrom)" == 1 && "$(entry "$T1" | jq .frozen)" == false ]]; check "T1 R2 carried from round 1" $?
xi_is "$T1" "$XI1"; check "carried XI is R1's frozen XI" $?
[[ "$(entry "$T1" | jq .valid)" == true && "$(entry "$T1" | jq '.missing | length')" == 0 ]]; check "carried XI valid, nothing missing" $?

echo "== trade: release P"
req POST "/auctions/$AID/players/$P/release" "" "$TA"
expect 200 .data.status upcoming
req GET "/auctions/$AID/rounds/$R2/lineups" "" "$TA"
[[ "$(entry "$T1" | jq -c .missing)" == "[\"$P\"]" && "$(entry "$T1" | jq .valid)" == false ]]; check "R2 T1 missing [P], invalid" $?
req GET "/auctions/$AID/rounds/$R1/lineups" "" "$TA"
[[ "$(entry "$T1" | jq --arg p "$P" '.playerIds | index($p) != null')" == true && "$(entry "$T1" | jq '.dropped | length')" == 0 ]]; check "R1 frozen T1 XI still holds P, nothing dropped" $?

echo "== re-sell P to T2"
dbtool set players "$P" "{\"status\":\"sold\",\"sale\":{\"teamId\":{\"\$oid\":\"$T2\"},\"price\":2000,\"lotId\":{\"\$oid\":\"000000000000000000000000\"},\"soldAt\":{\"\$date\":\"2026-01-01T00:00:00Z\"}}}" >/dev/null
dbtool inc teams "$T2" '{"squad.count":1,"squad.bowl":1,"purse.spent":2000}' >/dev/null
req PUT "/auctions/$AID/rounds/$R2/lineups/$T2" "{\"playerIds\":$XI2P}" "$TO2"
expect 200 .data.carriedFrom 0
req PUT "/auctions/$AID/rounds/$R2/lineups/$T1" "{\"playerIds\":$XI1}" "$TO1"
expect 422 .error.fields.playerIds "Shardul Thakur is not in your squad"

echo "== freeze on read, no writes"
dbtool set rounds "$R2" "{\"locksAt\":{\"\$date\":\"$(iso '-1 minute')\"}}" >/dev/null
req GET "/auctions/$AID/rounds/$R2/lineups" "" "$TA"
expect 200 '.data | length' 2
[[ "$(entry "$T1" | jq .frozen)" == true && "$(entry "$T1" | jq .carriedFrom)" == 1 ]]; check "T1 R2 frozen, carriedFrom 1" $?
[[ "$(entry "$T1" | jq -c .dropped)" == "[\"$P\"]" && "$(entry "$T1" | jq '.playerIds | length')" == 10 ]]; check "T1 R2 dropped [P], 10 playerIds" $?
xi_is "$T2" "$XI2P" && [[ "$(entry "$T2" | jq .frozen)" == true && "$(entry "$T2" | jq .carriedFrom)" == 0 ]]; check "T2 R2 own save frozen" $?
req GET "/auctions/$AID/rounds/$R3/lineups" "" "$TA"
[[ "$(entry "$T1" | jq .carriedFrom)" == 2 && "$(entry "$T1" | jq '.playerIds | length')" == 10 && "$(entry "$T1" | jq .valid)" == false ]]; check "R3 T1 carries R2's frozen 10 (invalid: pick 11)" $?
req PUT "/auctions/$AID/rounds/$R2/lineups/$T2" "{\"playerIds\":$XI2P}" "$TO2"
expect 409 .error.code ROUND_LOCKED
req GET "/auctions/$AID/rounds/$R3/lineups" "" "$TO1"
expect 200 '.data | length' 2

echo "== activity"
req GET "/auctions/$AID/hub" "" "$TA"
expect 200 '[.data.activity[] | select(.type == "lineup.saved")] | length >= 3' true

echo "== XI window: owners only between opensAt and locksAt, admins any time"
req POST "/auctions/$AID/rounds" "{\"name\":\"Week 5\",\"opensAt\":\"$(iso '+19 days')\",\"locksAt\":\"$(iso '+18 days')\"}" "$TA"
expect 422 .error.fields.opensAt "must be before the XI closes"
req POST "/auctions/$AID/rounds" "{\"name\":\"Week 5\",\"opensAt\":\"$(iso '+17 days')\",\"locksAt\":\"$(iso '+18 days')\"}" "$TA"
expect 201 .data.number 5
[[ "$(jq -r '.data.opensAt' <<<"$LAST_BODY")" != null ]]; check "round reports opensAt" $?
R5="$(jq -r .data.id <<<"$LAST_BODY")"
req PUT "/auctions/$AID/rounds/$R5/lineups/$T2" "{\"playerIds\":$XI2P}" "$TO2"
expect 409 .error.code ROUND_NOT_OPEN
req PUT "/auctions/$AID/rounds/$R5/lineups/$T2" "{\"playerIds\":$XI2P}" "$TA"
expect 200 .data.frozen false
req PATCH "/auctions/$AID/rounds/$R5" "{\"opensAt\":\"$(iso '+19 days')\"}" "$TA"
expect 422 .error.fields.opensAt "must be before the XI closes"
req PATCH "/auctions/$AID/rounds/$R5" "{\"locksAt\":\"$(iso '+16 days 23 hours')\"}" "$TA"
expect 422 .error.fields.locksAt "must be after the XI opens"
req PATCH "/auctions/$AID/rounds/$R5" "{\"opensAt\":\"$(iso '-1 hour')\"}" "$TA"
expect 200 .data.number 5
req PUT "/auctions/$AID/rounds/$R5/lineups/$T2" "{\"playerIds\":$XI2P}" "$TO2"
expect 200 .data.frozen false
req PATCH "/auctions/$AID/rounds/$R5" "{\"opensAt\":\"$(iso '+17 days')\"}" "$TA"
expect 200 .data.number 5
req PATCH "/auctions/$AID/rounds/$R5" '{"clearOpensAt":true}' "$TA"
expect 200 .data.opensAt null
req PUT "/auctions/$AID/rounds/$R5/lineups/$T2" "{\"playerIds\":$XI2P}" "$TO2"
expect 200 .data.frozen false

echo "== goroutines stay flat"
G1="$(goroutines_settled)"
[[ "$G1" -le "$((G0 + 1))" ]]; check "goroutines settled $G0 -> $G1" $?

summary
