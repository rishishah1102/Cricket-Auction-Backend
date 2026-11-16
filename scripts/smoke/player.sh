#!/usr/bin/env bash
# Smoke test for players: create/list/update/delete/release and local-auction linking.
#   SERVER_LOG=/path/to/server.log BASE=http://localhost:8086 scripts/smoke/player.sh
# There is no sale endpoint yet (Task 11), so a sale is seeded with dbtool: the
# player doc plus the team's purse.spent / squad counters, exactly as a sale writes them.
set -uo pipefail
cd "$(dirname "$0")"
# shellcheck source=lib.sh
source ./lib.sh
ROOT="$(cd ../.. && pwd)"

: "${SERVER_LOG:?set SERVER_LOG to the file the server output is teed into}"

TS="$(date +%s)"
TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT

dbtool() { (cd "$ROOT" && go run scripts/smoke/dbtool/main.go "$@"); }
check() { # check DESC COND_RESULT(0=ok)
  if [[ "$2" == 0 ]]; then echo "   ok   $1"; PASSED=$((PASSED+1)); else echo "   FAIL $1"; FAILED=$((FAILED+1)); fi
}

echo "== sign in A (admin), B (outsider), C, D"
login "smoke.pa.$TS@example.com"; TA="$TOKEN"
login "smoke.pb.$TS@example.com"; TB="$TOKEN"
login "smoke.pc.$TS@example.com"; TC="$TOKEN"; UC="$USER_ID"
login "smoke.pd.$TS@example.com"; TD="$TOKEN"; UD="$USER_ID"

req POST /auctions '{"name":"Player Smoke Cup","kind":"fantasy"}' "$TA"
expect 201 .data.status draft
AID="$(jq -r .data.id <<<"$LAST_BODY")"
CODE="$(jq -r .data.code <<<"$LAST_BODY")"
req POST /auctions/join "{\"code\":\"$CODE\"}" "$TC"
expect 200 .data.role viewer

echo "== non-Cloudinary photo is rejected"
req POST "/auctions/$AID/players" '{"name":"Photo Guy","role":"batter","photoUrl":"https://evil.test/p.png"}' "$TA"
expect 422 '.error.fields.photoUrl | test("hosted on")' true

echo "== create 3: numbers 1,2,3; default base price"
for n in "Virat K" "Rohit S" "Jasprit B"; do
  req POST "/auctions/$AID/players" "{\"name\":\"$n\",\"role\":\"batter\"}" "$TA"
  expect 201 .data.status upcoming
  NUMS+="$(jq -r .data.number <<<"$LAST_BODY") "
done
[[ "$NUMS" == "1 2 3 " ]]; check "numbers are 1 2 3 (got $NUMS)" $?
expect 201 .data.basePrice 0.20
P3="$(jq -r .data.id <<<"$LAST_BODY")"
expect 201 .data.version 1
req POST "/auctions/$AID/players" '{"name":"Price Man","role":"bowler","basePrice":1.5,"overseas":true,"country":"Australia"}' "$TA"
expect 201 .data.basePrice 1.50
req POST "/auctions/$AID/players" '{"name":"Bad Price","role":"bowler","basePrice":1.255}' "$TA"
expect 422 '.error.fields.basePrice | test("at most 2 decimals")' true
req POST "/auctions/$AID/players" '{"name":"Neg Price","role":"bowler","basePrice":-1}' "$TA"
expect 422 .error.fields.basePrice "must be zero or more"
req POST "/auctions/$AID/players" '{"name":"B","role":"pitcher"}' "$TA"
expect 422 '.error.fields | keys | join(",")' name,role

echo "== permissions"
req POST "/auctions/$AID/players" '{"name":"Viewer Try","role":"batter"}' "$TC"
expect 403 .error.code FORBIDDEN
req GET "/auctions/$AID/players" "" "$TC"
expect 200 '.data | length' 4
req GET "/auctions/$AID/players" "" "$TB"
expect 404 .error.code NOT_FOUND

echo "== 5 parallel creates: distinct numbers"
for i in 1 2 3 4 5; do
  curl -sS -X POST "$API/auctions/$AID/players" -H 'Content-Type: application/json' -H "Authorization: Bearer $TA" \
    --data "{\"name\":\"Parallel $i\",\"role\":\"allrounder\"}" -o "$TMP/par$i.json" -w '%{http_code}\n' >"$TMP/par$i.status" &
done
wait
ST="$(cat "$TMP"/par*.status | sort -u | tr '\n' ' ')"
[[ "$ST" == "201 " ]]; check "all parallel creates 201 (got $ST)" $?
DISTINCT="$(jq -r .data.number "$TMP"/par*.json | sort -u | wc -l)"
[[ "$DISTINCT" == 5 ]]; check "5 distinct numbers (got $DISTINCT)" $?
req GET "/auctions/$AID" "" "$TA"
expect 200 .data.counts.players 9

echo "== seed to 120 players"
for i in $(seq 10 120); do
  curl -sS -X POST "$API/auctions/$AID/players" -H 'Content-Type: application/json' -H "Authorization: Bearer $TA" \
    --data "{\"name\":\"Seed $i\",\"role\":\"bowler\",\"set\":\"Set $((i % 3))\"}" -o /dev/null
done
req GET "/auctions/$AID" "" "$TA"
expect 200 .data.counts.players 120

echo "== cursor pagination"
req GET "/auctions/$AID/players?limit=50" "" "$TA"
expect 200 '.data | length' 50
expect 200 .next 50
expect 200 '.data[0].number' 1
req GET "/auctions/$AID/players?after=50&limit=50" "" "$TA"
expect 200 '[.data[0].number, .data[-1].number] | @csv' '51,100'
expect 200 .next 100
req GET "/auctions/$AID/players?after=100&limit=50" "" "$TA"
expect 200 '.data | length' 20
expect 200 '.next' null
req GET "/auctions/$AID/players?limit=1000" "" "$TA"
expect 200 '.data | length' 100
req GET "/auctions/$AID/players?limit=abc" "" "$TA"
expect 422 .error.fields.limit "must be a whole number"
req GET "/auctions/$AID/players?status=weird" "" "$TA"
expect 422 .error.code VALIDATION_FAILED
req GET "/auctions/$AID/players?role=bowler&set=Set%201&limit=100" "" "$TA"
expect 200 '[.data[] | select(.role != "bowler" or .set != "Set 1")] | length' 0

echo "== name search is a literal prefix"
req POST "/auctions/$AID/players" '{"name":"Kabir Rao","role":"batter"}' "$TA"
expect 201 .data.nameLower null
req POST "/auctions/$AID/players" '{"name":"Akab Singh","role":"batter"}' "$TA"
req POST "/auctions/$AID/players" '{"name":"A.*Star","role":"batter"}' "$TA"
req GET "/auctions/$AID/players?q=kab" "" "$TA"
expect 200 '[.data[].name] | join(",")' "Kabir Rao"
req GET "/auctions/$AID/players?q=a.*" "" "$TA"
expect 200 '[.data[].name] | join(",")' 'A.*Star'
req GET "/auctions/$AID/players?q=AKAB" "" "$TA"
expect 200 '[.data[].name] | join(",")' "Akab Singh"

echo "== update: stale version, restricted fields"
req GET "/auctions/$AID/players/$P3" "" "$TA"
expect 200 .data.name "Jasprit B"
req PATCH "/auctions/$AID/players/$P3" '{"version":99,"name":"Jasprit Bumrah"}' "$TA"
expect 409 .error.code CONFLICT
req PATCH "/auctions/$AID/players/$P3" '{"version":1,"name":"Jasprit Bumrah","stats":{"matches":120,"runs":50,"wickets":160,"strikeRate":88.5},"basePrice":2}' "$TA"
expect 200 .data.version 2
expect 200 .data.name "Jasprit Bumrah"
expect 200 .data.basePrice 2.00
expect 200 .data.stats.wickets 160
req GET "/auctions/$AID/players?q=jasprit%20bum" "" "$TA"
expect 200 '.data | length' 1
req PATCH "/auctions/$AID/players/$P3" '{"version":1,"name":"Again"}' "$TA"
expect 409 .error.code CONFLICT
req PATCH "/auctions/$AID/players/not-an-id" '{"version":1}' "$TA"
expect 404 .error.code NOT_FOUND

echo "== sold player: delete blocked, restricted edits blocked, release"
req POST "/auctions/$AID/teams" '{"name":"Thunder XI"}' "$TA"
expect 201 .data.purse.left 120.00
TEAM_OID="$(jq -r .data.id <<<"$LAST_BODY")"
LOT_OID="$(printf '%024x' $((TS + 1)))"
dbtool set auctions "$AID" '{"counts.sold":1}'
dbtool set teams "$TEAM_OID" '{"purse.spent":{"$numberLong":"260"},"squad.count":1,"squad.bat":1}'
dbtool set players "$P3" "{\"status\":\"sold\",\"sale\":{\"teamId\":{\"\$oid\":\"$TEAM_OID\"},\"lotId\":{\"\$oid\":\"$LOT_OID\"},\"price\":{\"\$numberLong\":\"260\"},\"soldAt\":{\"\$date\":\"2026-01-01T00:00:00Z\"}}}"
req GET "/auctions/$AID/players/$P3" "" "$TA"
expect 200 .data.sale.price 2.60
req GET "/auctions/$AID/teams/$TEAM_OID" "" "$TA"
expect 200 '.data.players | map(.name) | join(",")' "Jasprit Bumrah"
expect 200 '.data.players[0].price' 2.60
expect 200 .data.purse.left 117.40
req DELETE "/auctions/$AID/players/$P3" "" "$TA"
expect 409 .error.message "Release this player before deleting."
req PATCH "/auctions/$AID/players/$P3" '{"version":2,"role":"keeper"}' "$TA"
expect 422 .error.fields.role "cannot change while the player is sold"
req PATCH "/auctions/$AID/players/$P3" '{"version":2,"basePrice":3,"overseas":true}' "$TA"
expect 422 '.error.fields | keys | join(",")' basePrice,overseas
req PATCH "/auctions/$AID/players/$P3" '{"version":2,"country":"India","basePrice":2}' "$TA"
expect 200 .data.country India
req GET "/auctions/$AID/players?status=sold" "" "$TA"
expect 200 '.data | length' 1
req GET "/auctions/$AID/players?teamId=$TEAM_OID" "" "$TA"
expect 200 '.data[0].id' "$P3"
req DELETE "/auctions/$AID/teams/$TEAM_OID" "" "$TA"
expect 409 .error.code TEAM_HAS_PLAYERS
req POST "/auctions/$AID/players/$P3/release" "" "$TC"
expect 403 .error.code FORBIDDEN
req POST "/auctions/$AID/players/$P3/release" "" "$TA"
expect 200 .data.status upcoming
expect 200 .data.sale null
expect 200 .data.version 4
req GET "/auctions/$AID/teams/$TEAM_OID" "" "$TA"
expect 200 .data.purse.left 120.00
expect 200 .data.purse.spent 0.00
expect 200 .data.squad.count 0
expect 200 '.data.players | length' 0
req GET "/auctions/$AID/players/$P3" "" "$TA"
expect 200 .data.status upcoming
[[ "$(dbtool count players "{\"_id\":{\"\$oid\":\"$P3\"},\"sale\":{\"\$exists\":true}}")" == 0 ]]; check "sale field removed in Mongo" $?
req GET "/auctions/$AID" "" "$TA"
expect 200 .data.counts.sold 0
req POST "/auctions/$AID/players/$P3/release" "" "$TA"
expect 409 .error.code CONFLICT

echo "== delete"
req DELETE "/auctions/$AID/players/$P3" "" "$TA"
expect 204
req GET "/auctions/$AID/players/$P3" "" "$TA"
expect 404 .error.code NOT_FOUND
req GET "/auctions/$AID" "" "$TA"
expect 200 .data.counts.players 122

echo "== deleting the auction removes its players and teams"
req POST /auctions '{"name":"Cascade Cup","kind":"fantasy"}' "$TA"
CID="$(jq -r .data.id <<<"$LAST_BODY")"
req POST "/auctions/$CID/teams" '{"name":"Cascade Team"}' "$TA"
req POST "/auctions/$CID/players" '{"name":"Cascade Player","role":"keeper"}' "$TA"
req DELETE "/auctions/$CID" "" "$TA"
expect 204
[[ "$(dbtool count players "{\"auctionId\":{\"\$oid\":\"$CID\"}}")" == 0 ]]; check "players removed with auction" $?
[[ "$(dbtool count teams "{\"auctionId\":{\"\$oid\":\"$CID\"}}")" == 0 ]]; check "teams removed with auction" $?

echo "== local auction: join links exactly one player"
req POST /auctions '{"name":"Friends Cup","kind":"local","rules":{"basePrice":0.5}}' "$TA"
LID="$(jq -r .data.id <<<"$LAST_BODY")"
LCODE="$(jq -r .data.code <<<"$LAST_BODY")"
req POST /auctions/join "{\"code\":\"$LCODE\"}" "$TC"
expect 200 .data.role viewer
req POST /auctions/join "{\"code\":\"$LCODE\"}" "$TC"
expect 200 .data.role viewer
req GET "/auctions/$LID/players" "" "$TA"
expect 200 '.data | length' 1
expect 200 '.data[0].userId' "$UC"
expect 200 '.data[0].number' 1
expect 200 '.data[0].basePrice' 0.50
expect 200 '.data[0].role' batter
[[ "$(dbtool count players "{\"auctionId\":{\"\$oid\":\"$LID\"},\"userId\":{\"\$oid\":\"$UC\"}}")" == 1 ]]; check "exactly one player for C in Mongo" $?
req GET "/auctions/$LID" "" "$TA"
expect 200 .data.counts.players 1
echo "   parallel joins by two new users"
login "smoke.pe.$TS@example.com"; TE="$TOKEN"
login "smoke.pf.$TS@example.com"; TF="$TOKEN"
for t in "$TE" "$TF" "$TE"; do
  curl -sS -X POST "$API/auctions/join" -H 'Content-Type: application/json' -H "Authorization: Bearer $t" \
    --data "{\"code\":\"$LCODE\"}" -o /dev/null -w '%{http_code}\n' >>"$TMP/pj.status" &
done
wait
echo "   statuses: $(tr '\n' ' ' <"$TMP/pj.status")"
req GET "/auctions/$LID/players" "" "$TA"
expect 200 '.data | length' 3
expect 200 '[.data[].number] | sort | @csv' '1,2,3'
req GET "/auctions/$LID" "" "$TA"
expect 200 .data.counts.players 3
echo "   admin invites known user D"
req POST "/auctions/$LID/members" "{\"email\":\"smoke.pd.$TS@example.com\",\"role\":\"viewer\"}" "$TA"
expect 201 .data.role viewer
req GET "/auctions/$LID/players" "" "$TA"
expect 200 '[.data[].userId] | map(select(. == "'"$UD"'")) | length' 1
echo "   delete local auction cascades players"
req DELETE "/auctions/$LID" "" "$TA"
expect 204
[[ "$(dbtool count players "{\"auctionId\":{\"\$oid\":\"$LID\"}}")" == 0 ]]; check "players removed with auction" $?

summary
