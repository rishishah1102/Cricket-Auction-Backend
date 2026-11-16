#!/usr/bin/env bash
# Smoke test for the workspace hub.
#   SERVER_LOG=/path/to/server.log BASE=http://localhost:8088 scripts/smoke/hub.sh
# Players are created through POST /players (bulk Excel import is a separate task).
set -uo pipefail
cd "$(dirname "$0")"
# shellcheck source=lib.sh
source ./lib.sh

: "${SERVER_LOG:?set SERVER_LOG to the file the server output is teed into}"

check() { if [[ "$2" == 0 ]]; then echo "   ok   $1"; PASSED=$((PASSED + 1)); else echo "   FAIL $1"; FAILED=$((FAILED + 1)); fi; }

TS="$(date +%s)"
echo "== sign in A (admin), B"
login "smoke.hub.a.$TS@example.com"; TA="$TOKEN"
req PATCH /me '{"name":"Hub Admin"}' "$TA"; expect 200
login "smoke.hub.b.$TS@example.com"; TB="$TOKEN"
req PATCH /me '{"name":"Hub Bee"}' "$TB"; expect 200

echo "== new auction"
req POST /auctions '{"name":"Hub Smoke League","kind":"fantasy"}' "$TA"
expect 201 .data.status draft
AID="$(jq -r .data.id <<<"$LAST_BODY")"
CODE="$(jq -r .data.code <<<"$LAST_BODY")"
SQMIN="$(jq -r .data.rules.squadMin <<<"$LAST_BODY")"
VER="$(jq -r .data.version <<<"$LAST_BODY")"
req POST /auctions/join "{\"code\":\"$CODE\"}" "$TB"
expect 200 .data.role viewer
MB="$(jq -r .data.memberId <<<"$LAST_BODY")"

req GET "/auctions/$AID/hub" "" "$TA"
expect 200 '.data.readiness | map(.key) | join(",")' players,teams,owners,rules,schedule
expect 200 '.data.readiness[] | select(.key=="players") | .done' false
expect 200 '.data.readiness[] | select(.key=="teams") | .done' false
expect 200 '.data.readiness[] | select(.key=="rules") | .done' true
expect 200 '.data.readiness[] | select(.key=="rules") | .detail' "Owners bid live · ₹120 Cr purse"
expect 200 '.data.readiness[] | select(.key=="schedule") | .done' false
expect 200 '.data.name' "Hub Smoke League"
req GET "/auctions/$AID/hub" "" "$TB"
expect 200 '.data.teams | length' 0

echo "== 2 teams + players >= 2 x squadMin (squadMin=$SQMIN)"
req POST "/auctions/$AID/teams" '{"name":"Hub Alpha"}' "$TA"; expect 201
T1="$(jq -r .data.id <<<"$LAST_BODY")"
req POST "/auctions/$AID/teams" '{"name":"Hub Beta"}' "$TA"; expect 201
N=$((2 * SQMIN))
for i in $(seq 1 "$N"); do
  OV=false; ((i % 3 == 0)) && OV=true
  req POST "/auctions/$AID/players" "{\"name\":\"Hub Player $i\",\"role\":\"batter\",\"overseas\":$OV}" "$TA" >/dev/null
done
req GET "/auctions/$AID/hub" "" "$TA"
expect 200 '.data.readiness[] | select(.key=="players") | .done' true
expect 200 '.data.readiness[] | select(.key=="players") | .detail' "$N players · $((N / 3)) overseas"
expect 200 '.data.readiness[] | select(.key=="teams") | .done' true
expect 200 '.data.readiness[] | select(.key=="owners") | .done' false
expect 200 '.data.teams | length' 2
expect 200 '.data.teams[0].left' 120.00
expect 200 '.data.teams[0].owners' 0

echo "== owner on one team only, then both"
req PATCH "/auctions/$AID/members/$MB" "{\"role\":\"owner\",\"teamId\":\"$T1\"}" "$TA"; expect 200
req GET "/auctions/$AID/hub" "" "$TA"
expect 200 '.data.readiness[] | select(.key=="owners") | .done' false
expect 200 '.data.teams[0].owners' 1

echo "== activity newest first with actor names"
expect 200 '.data.activity | length' 10
expect 200 '[.data.activity[].actorName | length > 0] | all' true
expect 200 '[.data.activity[].createdAt] | . == (sort | reverse)' true

echo "== bidMode auctioneer drops owners check"
req GET "/auctions/$AID/hub" "" "$TA"
VER="$(jq -r .data.version <<<"$LAST_BODY")"
req PATCH "/auctions/$AID" "{\"version\":$VER,\"rules\":{\"bidMode\":\"auctioneer\"}}" "$TA"
expect 200 .data.rules.bidMode auctioneer
req GET "/auctions/$AID/hub" "" "$TA"
expect 200 '.data.readiness | map(.key) | join(",")' players,teams,rules,schedule

echo "== non-member forbidden"
login "smoke.hub.c.$TS@example.com"; TC="$TOKEN"
req GET "/auctions/$AID/hub" "" "$TC"
expect 404 .error.code NOT_FOUND

echo "== goroutines stable across 50 hub calls"
G() { curl -sS "$BASE/debug/goroutines" | jq -r .data.goroutines; }
B="$(G)"
for _ in $(seq 1 50); do curl -sS -o /dev/null -H "Authorization: Bearer $TA" "$API/auctions/$AID/hub"; done
sleep 1
A="$(G)"
echo "   goroutines before=$B after=$A"
[[ "$B" == "$A" ]]; check "goroutine count unchanged" $?

summary
