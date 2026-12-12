#!/usr/bin/env bash
# Smoke test for teams.
#   SERVER_LOG=/path/to/server.log BASE=http://localhost:8085 scripts/smoke/team.sh
# Needs the repo's .env in the repo root (for dbtool).
# Not covered here (needs players, Task 10): the squad list in GET /teams/:id
# and the ApplySquadChange guards through real sales.
set -uo pipefail
cd "$(dirname "$0")"
# shellcheck source=lib.sh
source ./lib.sh
ROOT="$(cd ../.. && pwd)"

: "${SERVER_LOG:?set SERVER_LOG to the file the server output is teed into}"

TS="$(date +%s)"
dbtool() { (cd "$ROOT" && go run scripts/smoke/dbtool/main.go "$@"); }

echo "== sign in A (admin), B"
login "smoke.a.$TS@example.com"; TA="$TOKEN"
login "smoke.b.$TS@example.com"; TB="$TOKEN"

req POST /auctions '{"name":"Team Smoke League","kind":"fantasy"}' "$TA"
expect 201 .data.status draft
AID="$(jq -r .data.id <<<"$LAST_BODY")"
CODE="$(jq -r .data.code <<<"$LAST_BODY")"
req POST /auctions/join "{\"code\":\"$CODE\"}" "$TB"
expect 200 .data.role viewer
MB="$(jq -r .data.memberId <<<"$LAST_BODY")"

echo "== create: derived short code, purse"
req POST "/auctions/$AID/teams" '{"name":"Thunder XI"}' "$TA"
expect 201 .data.shortCode TX
expect 201 .data.purse.total 120.00
expect 201 .data.purse.left 120.00
expect 201 .data.purse.spent 0.00
expect 201 .data.color '#f5f7fa'
expect 201 .data.version 1
TID="$(jq -r .data.id <<<"$LAST_BODY")"

echo "== malformed team id is a 404; non-Cloudinary logo is rejected"
req GET "/auctions/$AID/teams/not-an-id" "" "$TA"
expect 404 .error.code NOT_FOUND
req POST "/auctions/$AID/teams" '{"name":"Logo Team","logoUrl":"https://evil.test/l.png"}' "$TA"
expect 422 '.error.fields.logoUrl | test("hosted on")' true

echo "== duplicates"
req POST "/auctions/$AID/teams" '{"name":"Thunder XI"}' "$TA"
expect 409 .error.code ALREADY_EXISTS
expect 409 '.error.fields | keys | join(",")' name
req POST "/auctions/$AID/teams" '{"name":"Tigers Xtra","shortCode":"tx"}' "$TA"
expect 409 .error.code ALREADY_EXISTS
expect 409 '.error.fields | keys | join(",")' shortCode

echo "== validation"
req POST "/auctions/$AID/teams" '{"name":"A","color":"red","shortCode":"TOOLONG"}' "$TA"
expect 422 '.error.fields | keys | join(",")' color,name,shortCode

echo "== roles"
req POST "/auctions/$AID/teams" '{"name":"Viewer Team"}' "$TB"
expect 403 .error.code FORBIDDEN
req GET "/auctions/$AID/teams" "" "$TB"
expect 200 '.data | length' 1

echo "== second team, list sorted by name, auction count"
req POST "/auctions/$AID/teams" '{"name":"Alpha Kings","color":"#112233"}' "$TA"
expect 201 .data.shortCode AK
expect 201 .data.color '#112233'
req GET "/auctions/$AID/teams" "" "$TA"
expect 200 '[.data[].name] | join(",")' "Alpha Kings,Thunder XI"
req GET "/auctions/$AID" "" "$TA"
expect 200 .data.counts.teams 2

echo "== update: version guard"
req PATCH "/auctions/$AID/teams/$TID" '{"version":1,"color":"#abcdef"}' "$TA"
expect 200 .data.color '#abcdef'
expect 200 .data.version 2
req PATCH "/auctions/$AID/teams/$TID" '{"version":1,"color":"#000000"}' "$TA"
expect 409 .error.code CONFLICT
req PATCH "/auctions/$AID/teams/$TID" '{"version":2,"name":"Alpha Kings"}' "$TA"
expect 409 .error.code ALREADY_EXISTS

echo "== owner invite, detail"
req PATCH "/auctions/$AID/members/$MB" "{\"role\":\"owner\",\"teamId\":\"$TID\"}" "$TA"
expect 200 .data.role owner
req GET "/auctions/$AID/teams/$TID" "" "$TB"
expect 200 '.data.owners | length' 1
expect 200 '.data.players | length' 0
expect 200 .data.purse.left 120.00

echo "== purse sync"
req GET "/auctions/$AID" "" "$TA"
VER="$(jq -r .data.version <<<"$LAST_BODY")"
req PATCH "/auctions/$AID" "{\"version\":$VER,\"rules\":{\"purse\":100}}" "$TA"
expect 200 .data.rules.purse 100.00
req GET "/auctions/$AID/teams" "" "$TA"
expect 200 '[.data[].purse.total] | join(",")' "100.00,100.00"

echo "== purse cut below spend is blocked"
dbtool set teams "$TID" '{"purse.spent":10000}'
req GET "/auctions/$AID" "" "$TA"
VER="$(jq -r .data.version <<<"$LAST_BODY")"
req PATCH "/auctions/$AID" "{\"version\":$VER,\"rules\":{\"purse\":50}}" "$TA"
expect 422 .error.code PURSE_BELOW_SPENT
expect 422 '.error.fields["rules.purse"]' "Purse can't be lower than what a team has already spent."
req GET "/auctions/$AID" "" "$TA"
expect 200 .data.rules.purse 100.00
expect 200 .data.version "$VER"
req GET "/auctions/$AID/teams/$TID" "" "$TA"
expect 200 .data.purse.total 100.00
dbtool set teams "$TID" '{"purse.spent":0}'

echo "== delete blocked while squad non-empty"
dbtool set teams "$TID" '{"squad.count":1}'
req DELETE "/auctions/$AID/teams/$TID" "" "$TA"
expect 409 .error.code TEAM_HAS_PLAYERS
expect 409 .error.message "Release this team's players before deleting it."

echo "== delete: owner demoted"
dbtool set teams "$TID" '{"squad.count":0}'
req DELETE "/auctions/$AID/teams/$TID" "" "$TA"
expect 204
req GET "/auctions/$AID/teams/$TID" "" "$TA"
expect 404 .error.code NOT_FOUND
req GET "/auctions/$AID/members" "" "$TA"
expect 200 "[.data[] | select(.email==\"smoke.b.$TS@example.com\")] | .[0] | [.role, .teamId] | @csv" '"viewer",'
req GET "/auctions/$AID" "" "$TA"
expect 200 .data.counts.teams 1

summary
