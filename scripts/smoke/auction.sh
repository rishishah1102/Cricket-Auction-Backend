#!/usr/bin/env bash
# Smoke test for auctions, members and role middleware.
#   SERVER_LOG=/path/to/server.log BASE=http://localhost:8084 scripts/smoke/auction.sh
# Run from anywhere; it needs the repo's .env in the repo root (for dbtool).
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

echo "== sign in A (admin), B, C, D"
login "smoke.a.$TS@example.com"; TA="$TOKEN"; UA="$USER_ID"
login "smoke.b.$TS@example.com"; TB="$TOKEN"; UB="$USER_ID"
login "smoke.c.$TS@example.com"; TC="$TOKEN"
login "smoke.d.$TS@example.com"; TD="$TOKEN"

echo "== create: defaults, code format"
req POST /auctions '{"name":"Weekend Premier League","kind":"fantasy"}' "$TA"
expect 201 .data.status draft
CODE="$(jq -r .data.code <<<"$LAST_BODY")"
AID="$(jq -r .data.id <<<"$LAST_BODY")"
[[ "$CODE" =~ ^WPL-[0-9ABCDEFGHJKMNPQRSTVWXYZ]{6}$ ]] && { echo "   ok   code $CODE matches ^WPL-[crockford]{6}\$"; PASSED=$((PASSED+1)); } || { echo "   FAIL code $CODE"; FAILED=$((FAILED+1)); }
expect 201 .data.rules.purse 120.00
expect 201 .data.rules.basePrice 0.20
expect 201 '.data.rules | [.squadMin,.squadMax,.overseasMax,.bidMode,.reserveForMinSquad] | @csv' '18,25,8,"owners",true'
expect 201 '[.data.rules.increments[] | [.upTo,.step] | @csv] | join(" ")' '1.00,0.05 2.00,0.10 5.00,0.20 0.00,0.25'
expect 201 .data.version 1

echo "== create: validation"
echo "== image URLs must be on the configured Cloudinary host"
req POST /auctions '{"name":"Img Cup","kind":"fantasy","imageUrl":"https://evil.test/x.png"}' "$TA"
expect 422 .error.code VALIDATION_FAILED
expect 422 '.error.fields.imageUrl | test("hosted on")' true
req POST /auctions '{"name":"Img Cup","kind":"fantasy","imageUrl":"https://res.cloudinary.com/demo/image/upload/x.png"}' "$TA"
expect 201 .data.imageUrl "https://res.cloudinary.com/demo/image/upload/x.png"

echo "== readiness"
[[ "$(curl -s -o /dev/null -w '%{http_code}' "$BASE/readyz")" == 200 ]] && { echo "   ok   readyz 200"; PASSED=$((PASSED+1)); } || { echo "   FAIL readyz"; FAILED=$((FAILED+1)); }

req POST /auctions '{"name":"X Y Z","kind":"local","rules":{"purse":1,"basePrice":0.2,"squadMin":18}}' "$TA"
expect 422 .error.code VALIDATION_FAILED
expect 422 '.error.fields["rules.purse"] | type' string
req POST /auctions '{"name":"Dec Test","kind":"local","rules":{"basePrice":0.123}}' "$TA"
expect 422 '.error.fields["rules.basePrice"] | test("at most 2 decimals")' true
req POST /auctions '{"name":"A","kind":"nope"}' "$TA"
expect 422 '.error.fields | keys | join(",")' kind,name

echo "== join: normalised code, idempotent, parallel"
req POST /auctions/join "{\"code\":\"  $(tr '[:upper:]' '[:lower:]' <<<"$CODE")  \"}" "$TB"
expect 200 .data.role viewer
MB="$(jq -r .data.memberId <<<"$LAST_BODY")"
req POST /auctions/join '{"code":"NOPE-000000"}' "$TB"
expect 404 .error.message "No auction with that code."
# fresh user E joins twice in parallel
login "smoke.e.$TS@example.com"; TE="$TOKEN"
for i in 1 2; do
  curl -sS -X POST "$API/auctions/join" -H 'Content-Type: application/json' -H "Authorization: Bearer $TE" \
    --data "{\"code\":\"$CODE\"}" -o "$TMP/join$i.json" -w '%{http_code}\n' >"$TMP/join$i.status" &
done
wait
echo "   parallel join statuses: $(cat "$TMP/join1.status") $(cat "$TMP/join2.status")"
if [[ "$(cat "$TMP/join1.status")" == 200 && "$(cat "$TMP/join2.status")" == 200 \
   && "$(jq -r .data.memberId "$TMP/join1.json")" == "$(jq -r .data.memberId "$TMP/join2.json")" ]]; then
  echo "   ok   both 200, same memberId"; PASSED=$((PASSED+1))
else
  echo "   FAIL parallel join"; FAILED=$((FAILED+1))
fi
req GET "/auctions/$AID/members" "" "$TA"
expect 200 '.data | length' 3
expect 200 "[.data[] | select(.email==\"smoke.e.$TS@example.com\")] | length" 1

echo "== local auction: C joins (player link deferred to Task 10)"
req POST /auctions '{"name":"Friends Cup","kind":"local"}' "$TA"
expect 201 .data.kind local
LID="$(jq -r .data.id <<<"$LAST_BODY")"; LCODE="$(jq -r .data.code <<<"$LAST_BODY")"
req POST /auctions/join "{\"code\":\"$LCODE\"}" "$TC"
expect 200 .data.role viewer
echo "   DEFERRED: GET /auctions/$LID/players showing exactly one player linked to C (needs Task 10)"

echo "== access control"
req GET "/auctions/$AID" "" "$TD"
expect 404 .error.code NOT_FOUND
req GET "/auctions/$AID" "" "$TB"
expect 200 .data.id "$AID"
req PATCH "/auctions/$AID" '{"version":1,"name":"Hacked"}' "$TB"
expect 403 .error.code FORBIDDEN
req GET "/auctions/not-an-id" "" "$TA"
expect 404 .error.code NOT_FOUND

echo "== last admin guard"
req GET "/auctions/$AID/members" "" "$TA"
MA="$(jq -r ".data[] | select(.userId==\"$UA\") | .id" <<<"$LAST_BODY")"
req PATCH "/auctions/$AID/members/$MA" '{"role":"viewer"}' "$TA"
expect 422 .error.code LAST_ADMIN
req DELETE "/auctions/$AID/members/$MA" "" "$TA"
expect 422 .error.code LAST_ADMIN

echo "== owner invite needs a team"
req POST "/auctions/$AID/members" '{"email":"owner@x.test","role":"owner"}' "$TA"
expect 422 '.error.fields.teamId | type' string

echo "== optimistic version: two admins, same version"
req PATCH "/auctions/$AID/members/$MB" '{"role":"admin"}' "$TA"
expect 200 .data.role admin
req PATCH "/auctions/$AID" '{"version":1,"name":"Weekend Premier League 2"}' "$TA"
expect 200 .data.version 2
req PATCH "/auctions/$AID" '{"version":1,"name":"Weekend Premier League 3"}' "$TB"
expect 409 .error.code CONFLICT

echo "== invite pending email, bind on sign-in"
NEW="new.$TS@x.test"
req POST "/auctions/$AID/members" "{\"email\":\"$NEW\",\"role\":\"viewer\"}" "$TA"
expect 201 .data.userId null
for _ in $(seq 1 50); do grep -q "next=%2Fa%2F$AID" "$SERVER_LOG" && break; sleep 0.1; done
INV="$(grep "next=%2Fa%2F$AID" "$SERVER_LOG" | tail -1)"
grep -q "You're invited to" <<<"$INV"; check "invite email sent with the invite subject" $?
grep -q "as a viewer" <<<"$INV"; check "invite email names the role" $?
grep -q "signin?email=" <<<"$INV"; check "invite email links to sign-in with the address filled in" $?
req POST "/auctions/$AID/members" "{\"email\":\"$NEW\",\"role\":\"viewer\"}" "$TA"
expect 409 .error.code ALREADY_EXISTS
[[ "$(grep -c "next=%2Fa%2F$AID" "$SERVER_LOG")" == 1 ]]; check "a rejected duplicate invite sends no email" $?
login "$NEW"; TNEW="$TOKEN"
req GET /me/auctions "" "$TNEW"
expect 200 "[.data[] | select(.id==\"$AID\")] | length" 1
expect 200 ".data[0].role" viewer

echo "== rules locked once live"
req GET "/auctions/$AID" "" "$TA"
VER="$(jq -r .data.version <<<"$LAST_BODY")"
dbtool set auctions "$AID" '{"wentLiveAt":{"$date":"2026-01-01T00:00:00Z"}}'
req PATCH "/auctions/$AID" "{\"version\":$VER,\"rules\":{\"purse\":130}}" "$TA"
expect 422 .error.code RULES_LOCKED
expect 422 .error.message "Rules are locked once the auction has gone live."
req PATCH "/auctions/$AID" "{\"version\":$VER,\"name\":\"Renamed While Live\"}" "$TA"
expect 200 .data.name "Renamed While Live"

echo "== rules update before live (second auction)"
req GET "/auctions/$LID" "" "$TA"
req PATCH "/auctions/$LID" '{"version":1,"rules":{"purse":150}}' "$TA"
expect 200 .data.rules.purse 150.00
expect 200 .data.rules.basePrice 0.20

echo "== money unit and role minimums"
req POST /auctions '{"name":"Lakh League","kind":"local","rules":{"purse":500,"basePrice":5,"squadMin":11,"squadMax":15,"overseasMax":0,"bidMode":"owners","unit":"l","minBat":4,"increments":[{"upTo":0,"step":1}]}}' "$TA"
expect 201 .data.rules.unit l
expect 201 .data.rules.purse 500.00
expect 201 .data.rules.minBat 0
LID="$(jq -r .data.id <<<"$LAST_BODY")"; LV="$(jq -r .data.version <<<"$LAST_BODY")"
req PATCH "/auctions/$LID" "{\"version\":$LV,\"rules\":{\"unit\":\"k\"}}" "$TA"
expect 200 .data.rules.unit k
req POST /auctions '{"name":"Bad Unit","kind":"local","rules":{"unit":"m"}}' "$TA"
expect 422 '.error.fields["rules.unit"]' "must be one of: cr, l, k"
req POST /auctions '{"name":"Ipl Cr","kind":"fantasy","rules":{"unit":"l","minBat":5,"minBowl":5,"minAr":2,"minWk":1}}' "$TA"
expect 201 .data.rules.unit cr
expect 201 '[.data.rules.minBat,.data.rules.minBowl,.data.rules.minAr,.data.rules.minWk] | @csv' '5,5,2,1'
req POST /auctions '{"name":"Too Many Mins","kind":"fantasy","rules":{"minBat":10,"minBowl":10,"minAr":5,"minWk":2}}' "$TA"
expect 422 '.error.fields["rules.minBat"] | test("more than squadMax")' true
req POST /auctions '{"name":"Small Purse","kind":"local","rules":{"purse":0.5,"unit":"k"}}' "$TA"
expect 422 '.error.fields["rules.purse"] | test(" K")' true

echo "== delete: draft only, members cascade"
dbtool set auctions "$AID" '{"status":"live"}'
req DELETE "/auctions/$AID" "" "$TA"
expect 409 .error.message "Only draft auctions can be deleted."
req DELETE "/auctions/$LID" "" "$TA"
expect 204
req GET "/auctions/$LID" "" "$TA"
expect 404 .error.code NOT_FOUND
echo "   members left for deleted auction: $(dbtool count auction_members "{\"auctionId\":{\"\$oid\":\"$LID\"}}")"
[[ "$(dbtool count auction_members "{\"auctionId\":{\"\$oid\":\"$LID\"}}")" == 0 ]] && { echo "   ok   members gone"; PASSED=$((PASSED+1)); } || { echo "   FAIL members remain"; FAILED=$((FAILED+1)); }

echo "== demote self once another admin exists"
req PATCH "/auctions/$AID/members/$MA" '{"role":"viewer"}' "$TA"
expect 200 .data.role viewer

summary
