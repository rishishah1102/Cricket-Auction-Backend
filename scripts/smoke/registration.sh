#!/usr/bin/env bash
# Smoke test for local-auction registration: form, link, player email/answers
# and the public sign-up endpoints.
#   SERVER_LOG=/path/to/server.log BASE=http://localhost:8093 scripts/smoke/registration.sh
set -uo pipefail
cd "$(dirname "$0")"
# shellcheck source=lib.sh
source ./lib.sh

: "${SERVER_LOG:?set SERVER_LOG to the file the server output is teed into}"
TS="$(date +%s)"
check() { if [[ "$2" == 0 ]]; then echo "   ok   $1"; PASSED=$((PASSED+1)); else echo "   FAIL $1"; FAILED=$((FAILED+1)); fi; }
future() { date -u -d "+$1" +%Y-%m-%dT%H:%M:%SZ; }

# pub METHOD TOKEN [JSON]: the public endpoints, no auth.
pub() { req "$1" "/register/$2" "${3:-}"; }

echo "== sign in admin A and owner O"
login "smoke.ra.$TS@example.com"; TA="$TOKEN"
login "smoke.ro.$TS@example.com"; TO="$TOKEN"

req POST /auctions '{"name":"Reg Smoke Club","kind":"local"}' "$TA"; expect 201
AID="$(jq -r .data.id <<<"$LAST_BODY")"; ACODE="$(jq -r .data.code <<<"$LAST_BODY")"
req POST /auctions '{"name":"Reg Smoke IPL","kind":"fantasy"}' "$TA"; expect 201
FID="$(jq -r .data.id <<<"$LAST_BODY")"

echo "== T1: form"
req GET "/auctions/$AID/registration" "" "$TA"
expect 200 '.data.form.questions | length' 4
expect 200 '.data.form.questions[0].id + "," + .data.form.questions[1].id + "," + .data.form.questions[2].id' "name,email,role"
expect 200 '.data.form.questions[2].required' true
expect 200 '.data.link' null
Q="$(jq -c '.data.form.questions' <<<"$LAST_BODY")"
NEWQ="$(jq -c '. + [{"label":"Batting hand","type":"choice","options":["Left","Right"],"required":true},{"label":"Age","type":"number"}]' <<<"$Q")"
req PUT "/auctions/$AID/registration/form" "{\"questions\":$NEWQ,\"version\":0}" "$TA"
expect 200 '.data.version' 1
HAND="$(jq -r '.data.questions[4].id' <<<"$LAST_BODY")"
AGE="$(jq -r '.data.questions[5].id' <<<"$LAST_BODY")"
check "choice question got an id" "$([[ ${#HAND} == 8 ]]; echo $?)"
FORM="$(jq -c '.data.questions' <<<"$LAST_BODY")"
req PUT "/auctions/$AID/registration/form" "{\"questions\":$FORM,\"version\":0}" "$TA"
expect 409
NOEMAIL="$(jq -c 'del(.[1])' <<<"$FORM")"
req PUT "/auctions/$AID/registration/form" "{\"questions\":$NOEMAIL,\"version\":1}" "$TA"
expect 422
req PUT "/auctions/$FID/registration/form" "{\"questions\":$FORM,\"version\":0}" "$TA"
expect 422 .error.code NOT_LOCAL

echo "== T1: link"
req PUT "/auctions/$AID/registration/link" "{\"enabled\":true}" "$TA"
expect 422 '.error.fields.expiresAt | length > 0' true
req PUT "/auctions/$AID/registration/link" "{\"enabled\":true,\"expiresAt\":\"$(future '1 hour')\"}" "$TA"
expect 200 .data.status open
expect 200 .data.cap 200
TOK="$(jq -r .data.token <<<"$LAST_BODY")"
check "token is long" "$([[ ${#TOK} -ge 32 ]]; echo $?)"
req POST "/auctions/$AID/registration/link/rotate" "" "$TA"; expect 200
TOK2="$(jq -r .data.token <<<"$LAST_BODY")"
check "rotate gives a new token" "$([[ "$TOK2" != "$TOK" ]]; echo $?)"

echo "== T2: admin-created local players"
req POST "/auctions/$AID/players" "{\"name\":\"Admin Made\",\"email\":\"Made.$TS@Example.com\",\"answers\":{\"$HAND\":\"Left\",\"$AGE\":31}}" "$TA"
expect 201 .data.email "made.$TS@example.com"
expect 201 ".data.answers[\"$HAND\"]" Left
PM="$(jq -r .data.id <<<"$LAST_BODY")"; PMV="$(jq -r .data.version <<<"$LAST_BODY")"
req POST "/auctions/$AID/players" "{\"name\":\"Admin Dup\",\"email\":\"made.$TS@example.com\",\"answers\":{\"$HAND\":\"Left\"}}" "$TA"
expect 422 .error.fields.email "This email is already registered for this auction."
req POST "/auctions/$AID/players" "{\"name\":\"Bad Hand\",\"email\":\"bad.$TS@example.com\",\"answers\":{\"$HAND\":\"Both\"}}" "$TA"
expect 422 ".error.fields[\"answers.$HAND\"] | length > 0" true
req POST "/auctions/$AID/players" "{\"name\":\"No Email\",\"answers\":{\"$HAND\":\"Left\"}}" "$TA"
expect 422 '.error.fields.email | length > 0' true
req POST "/auctions/$AID/players" "{\"name\":\"Missing Hand\",\"email\":\"mh.$TS@example.com\"}" "$TA"
expect 422 ".error.fields[\"answers.$HAND\"] | length > 0" true
req PATCH "/auctions/$AID/players/$PM" "{\"version\":$PMV,\"answers\":{\"$AGE\":null,\"$HAND\":\"Right\"}}" "$TA"
expect 200 ".data.answers | has(\"$AGE\")" false
expect 200 ".data.answers[\"$HAND\"]" Right
req POST "/auctions/$FID/players" '{"name":"No Role IPL"}' "$TA"
expect 422 '.error.fields.role | length > 0' true

echo "== T2: type change blocked once answered"
CHANGED="$(jq -c --arg id "$HAND" 'map(if .id == $id then .type = "text" | del(.options) else . end)' <<<"$FORM")"
req PUT "/auctions/$AID/registration/form" "{\"questions\":$CHANGED,\"version\":1}" "$TA"
expect 422

echo "== T2: non-admin never sees emails"
req POST "/auctions/$AID/members" "{\"email\":\"smoke.ro.$TS@example.com\",\"role\":\"viewer\"}" "$TA"
login "smoke.ro.$TS@example.com"; TO="$TOKEN"
req GET "/auctions/$AID/players" "" "$TO"; expect 200
check "no email key for owner" "$(jq -e '[.data[] | has("email")] | any | not' <<<"$LAST_BODY" >/dev/null; echo $?)"
req GET "/auctions/$AID/players/$PM" "" "$TO"; expect 200 '.data | has("email")' false
req GET "/auctions/$AID/registration" "" "$TO"; expect 200 '.data | has("link")' false

echo "== T3: public GET"
pub GET "$TOK2"; expect 200 .data.status open
expect 200 .data.auctionName "Reg Smoke Club"
check "public GET leaks no ids/counts" "$(jq -e '.data | (has("id") or has("counts") or has("auctionId") or has("count"))| not' <<<"$LAST_BODY" >/dev/null; echo $?)"
pub GET "$TOK"; expect 404 .data.status invalid
pub GET "bad!token"; expect 404

echo "== T3: public POST"
ANS="{\"answers\":{\"name\":\"Link Player\",\"email\":\"link.$TS@example.com\",\"role\":\"Bowler\",\"$HAND\":\"Right\"}}"
pub POST "$TOK2" "$ANS"; expect 201 .data.name "Link Player"
pub POST "$TOK2" "$ANS"; expect 422 .error.fields.email "This email is already registered for this auction."
pub POST "$TOK2" "{\"answers\":{\"name\":\"No Role\",\"email\":\"norole.$TS@example.com\",\"$HAND\":\"Right\"}}"; expect 422 .error.fields.role "is required"
pub POST "$TOK2" "{\"answers\":{\"name\":\"Keeper Kid\",\"email\":\"wk.$TS@example.com\",\"role\":\"Wicket-keeper\",\"$HAND\":\"Right\"}}"; expect 201 .data.name "Keeper Kid"
pub POST "$TOK2" "{\"answers\":{\"name\":\"X Y\",\"email\":\"xy.$TS@example.com\",\"$HAND\":\"Right\",\"zzz\":\"1\"}}"; expect 422
req GET "/auctions/$AID/players?q=link%20player" "" "$TA"
expect 200 '.data[0].source' registration
expect 200 '.data[0].role' bowler

echo "== T3: parallel same email -> one player"
P="{\"answers\":{\"name\":\"Twin Tap\",\"email\":\"twin.$TS@example.com\",\"role\":\"Batter\",\"$HAND\":\"Left\"}}"
for i in 1 2 3; do curl -s -o /dev/null -w '%{http_code}\n' -X POST -H 'Content-Type: application/json' --data "$P" "$API/register/$TOK2" & done > /tmp/reg-par-$$ ; wait
check "exactly one 201 for same email" "$([[ $(grep -c 201 /tmp/reg-par-$$) == 1 ]]; echo $?)"

echo "== T3: cap boundary"
req GET "/auctions/$AID/registration" "" "$TA"; CNT="$(jq -r .data.link.count <<<"$LAST_BODY")"
req PUT "/auctions/$AID/registration/link" "{\"enabled\":true,\"expiresAt\":\"$(future '1 hour')\",\"cap\":$((CNT+1))}" "$TA"; expect 200
for i in 1 2; do curl -s -o /dev/null -w '%{http_code}\n' -X POST -H 'Content-Type: application/json' \
  --data "{\"answers\":{\"name\":\"Cap $i\",\"email\":\"cap$i.$TS@example.com\",\"role\":\"Batter\",\"$HAND\":\"Left\"}}" "$API/register/$TOK2" & done > /tmp/reg-cap-$$ ; wait
check "cap: one 201 and one 410" "$([[ $(grep -c 201 /tmp/reg-cap-$$) == 1 && $(grep -c 410 /tmp/reg-cap-$$) == 1 ]]; echo $?)"
pub GET "$TOK2"; expect 200 .data.status full
rm -f /tmp/reg-par-$$ /tmp/reg-cap-$$

echo "== T3: off / expired / old token / started"
req PUT "/auctions/$AID/registration/link" "{\"enabled\":false,\"expiresAt\":\"$(future '1 hour')\",\"cap\":500}" "$TA"; expect 200 .data.status off
pub POST "$TOK2" "{\"answers\":{\"name\":\"Off Guy\",\"email\":\"off.$TS@example.com\",\"$HAND\":\"Left\"}}"; expect 410 .error.fields.reason off
req PUT "/auctions/$AID/registration/link" "{\"enabled\":true,\"expiresAt\":\"$(future '1 hour')\",\"cap\":500}" "$TA"; expect 200 .data.status open
dbtool set auctions "$AID" '{"registration.link.expiresAt":{"$date":"2020-01-01T00:00:00Z"}}'
pub GET "$TOK2"; expect 200 .data.status expired
pub POST "$TOK2" "{\"answers\":{\"name\":\"Late Guy\",\"email\":\"late.$TS@example.com\",\"$HAND\":\"Left\"}}"; expect 410 .error.fields.reason expired
pub POST "$TOK" "{\"answers\":{\"name\":\"Old Link\",\"email\":\"old.$TS@example.com\",\"$HAND\":\"Left\"}}"; expect 410 .error.fields.reason invalid
req PUT "/auctions/$AID/registration/link" "{\"enabled\":true,\"expiresAt\":\"$(future '1 hour')\",\"cap\":500}" "$TA"; expect 200
dbtool set auctions "$AID" '{"status":"live"}'
pub GET "$TOK2"; expect 200 .data.status started
pub POST "$TOK2" "{\"answers\":{\"name\":\"Live Guy\",\"email\":\"live.$TS@example.com\",\"$HAND\":\"Left\"}}"; expect 410 .error.fields.reason started
dbtool set auctions "$AID" '{"status":"draft"}'

echo "== review: built-in ids are reserved for built-in questions"
req GET "/auctions/$AID/registration" "" "$TA"; FV="$(jq -r .data.form.version <<<"$LAST_BODY")"
REG="$LAST_BODY"
NOROLE="$(jq -c '[.data.form.questions[] | select(.type != "role")]' <<<"$REG")"
req PUT "/auctions/$AID/registration/form" "{\"questions\":$NOROLE,\"version\":$FV}" "$TA"
expect 422 .error.fields.questions "the playing role question must be third"
CRAFT="$(jq -c '.data.form.questions + [{"id":"role","label":"Fake","type":"text","required":true}]' <<<"$REG")"
req PUT "/auctions/$AID/registration/form" "{\"questions\":$CRAFT,\"version\":$FV}" "$TA"
expect 200 '[.data.questions[] | select(.label == "Fake") | .id == "role"] | any' false

echo "== review: joining member gets email; backfilled on sign-in; taken email does not block join"
login "smoke.rj.$TS@example.com"; TJ="$TOKEN"
req POST /auctions/join "{\"code\":\"$ACODE\"}" "$TJ"; expect 200
req GET "/auctions/$AID/players?q=smoke.rj" "" "$TA"
JP="$(jq -r '.data[0].id' <<<"$LAST_BODY")"
expect 200 '.data[0].email' "smoke.rj.$TS@example.com"
dbtool set players "$JP" '{"email":""}'
login "smoke.rj.$TS@example.com"
req GET "/auctions/$AID/players/$JP" "" "$TA"; expect 200 .data.email "smoke.rj.$TS@example.com"
JV="$(jq -r .data.version <<<"$LAST_BODY")"
req PATCH "/auctions/$AID/players/$JP" "{\"version\":$JV,\"email\":\"smoke.rk.$TS@example.com\"}" "$TA"; expect 200
login "smoke.rk.$TS@example.com"; TK="$TOKEN"
req POST /auctions/join "{\"code\":\"$ACODE\"}" "$TK"; expect 200

echo
echo "passed $PASSED  failed $FAILED"
[[ "$FAILED" == 0 ]]
