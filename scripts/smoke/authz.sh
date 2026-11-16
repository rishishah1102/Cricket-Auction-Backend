#!/usr/bin/env bash
# Authorization sweep: every auction-scoped route x {no token, outsider, viewer, owner, admin}.
#   SERVER_LOG=/path/to/server.log BASE=http://localhost:8080 scripts/smoke/authz.sh
# Needs the repo's .env in the repo root (for dbtool, used to mark one player sold).
#
# Expected:
#   no token  -> 401
#   outsider  -> 404 (not a member: the auction is hidden)
#   viewer / owner -> 2xx on read routes, 403 on admin routes
#   admin     -> 2xx
# Destructive admin rows use throwaway records, and the admin call for each
# route runs last, so later rows still see their fixtures.
set -uo pipefail
cd "$(dirname "$0")"
# shellcheck source=lib.sh
source ./lib.sh
ROOT="$(cd ../.. && pwd)"
FX="$PWD/fixtures"

: "${SERVER_LOG:?set SERVER_LOG to the file the server output is teed into}"
[[ -f "$FX/template.xlsx" ]] || { echo "missing fixtures/template.xlsx" >&2; exit 2; }

TS="$(date +%s)"
dbtool() { (cd "$ROOT" && go run scripts/smoke/dbtool/main.go "$@"); }
quiet_req() { req "$@" >/dev/null; }

echo "== seed: admin, owner (with team), viewer, outsider"
login "smoke.z.admin.$TS@example.com"; TADMIN="$TOKEN"
login "smoke.z.owner.$TS@example.com"; TOWNER="$TOKEN"
login "smoke.z.viewer.$TS@example.com"; TVIEWER="$TOKEN"
login "smoke.z.out.$TS@example.com"; TOUT="$TOKEN"

quiet_req POST /auctions '{"name":"Authz Smoke Cup","kind":"fantasy"}' "$TADMIN"
expect 201 .data.status draft || exit 2
AID="$(jq -r .data.id <<<"$LAST_BODY")"
CODE="$(jq -r .data.code <<<"$LAST_BODY")"
A="/auctions/$AID"

quiet_req POST "$A/teams" '{"name":"Owner XI"}' "$TADMIN"; expect 201 || exit 2
T1="$(jq -r .data.id <<<"$LAST_BODY")"; T1V="$(jq -r .data.version <<<"$LAST_BODY")"
quiet_req POST "$A/teams" '{"name":"Throwaway XI"}' "$TADMIN"; expect 201 || exit 2
T3="$(jq -r .data.id <<<"$LAST_BODY")"
quiet_req POST "$A/teams" '{"name":"Sold Side"}' "$TADMIN"; expect 201 || exit 2
T2="$(jq -r .data.id <<<"$LAST_BODY")"

quiet_req POST "$A/players" '{"name":"Keep One","role":"batter"}' "$TADMIN"; expect 201 || exit 2
P1="$(jq -r .data.id <<<"$LAST_BODY")"
quiet_req POST "$A/players" '{"name":"Throw Two","role":"bowler"}' "$TADMIN"; expect 201 || exit 2
P2="$(jq -r .data.id <<<"$LAST_BODY")"
quiet_req POST "$A/players" '{"name":"Sold Three","role":"batter"}' "$TADMIN"; expect 201 || exit 2
P3="$(jq -r .data.id <<<"$LAST_BODY")"

quiet_req POST /auctions/join "{\"code\":\"$CODE\"}" "$TOWNER"; expect 200 .data.role viewer || exit 2
MOWNER="$(jq -r .data.memberId <<<"$LAST_BODY")"
quiet_req PATCH "$A/members/$MOWNER" "{\"role\":\"owner\",\"teamId\":\"$T1\"}" "$TADMIN"; expect 200 .data.role owner || exit 2
quiet_req POST /auctions/join "{\"code\":\"$CODE\"}" "$TVIEWER"; expect 200 .data.role viewer || exit 2
quiet_req POST "$A/members" "{\"email\":\"authz.invite.$TS@x.test\",\"role\":\"viewer\"}" "$TADMIN"; expect 201 || exit 2
ME="$(jq -r .data.id <<<"$LAST_BODY")"
[[ -n "$ME" && "$ME" != null ]] || { echo "FATAL: no member id in invite response" >&2; exit 2; }

# P3 is sold to T2 so /release has something to release.
LOT="$(printf '%024x' $((TS + 1)))"
dbtool set auctions "$AID" '{"counts.sold":1}' >/dev/null
dbtool set teams "$T2" '{"purse.spent":{"$numberLong":"260"},"squad.count":1,"squad.bat":1}' >/dev/null
dbtool set players "$P3" "{\"status\":\"sold\",\"sale\":{\"teamId\":{\"\$oid\":\"$T2\"},\"lotId\":{\"\$oid\":\"$LOT\"},\"price\":{\"\$numberLong\":\"260\"},\"soldAt\":{\"\$date\":\"2026-01-01T00:00:00Z\"}}}" >/dev/null

quiet_req GET "$A" "" "$TADMIN"; AVER="$(jq -r .data.version <<<"$LAST_BODY")"

# call TOKEN METHOD PATH BODY|@FILE -> prints the HTTP status only.
call() {
  local token="$1" method="$2" path="$3" body="${4:-}"
  local args=(-sS -o /dev/null -w '%{http_code}' -X "$method" "$API$path")
  [[ -n "$token" ]] && args+=(-H "Authorization: Bearer $token")
  if [[ "$body" == @* ]]; then args+=(-F "file=@${body#@}")
  elif [[ -n "$body" ]]; then args+=(-H 'Content-Type: application/json' --data "$body"); fi
  curl "${args[@]}" || echo 000
}

ROLES=(none outsider viewer owner admin)
TOKS=("" "$TOUT" "$TVIEWER" "$TOWNER" "$TADMIN")
FAIL=0; ROWS=0
printf '\n%-7s %-46s %-9s %-9s %-9s %-9s %-9s\n' KIND ROUTE none outsider viewer owner admin

# sweep KIND(read|admin) METHOD PATH [BODY]
sweep() {
  local kind="$1" method="$2" path="$3" body="${4:-}" i st want line mark
  line=""
  for i in 0 1 2 3 4; do
    st="$(call "${TOKS[$i]}" "$method" "$path" "$body")"
    case "${ROLES[$i]}" in
      none) want=401 ;;
      outsider) want=404 ;;
      viewer|owner) [[ "$kind" == read ]] && want=2xx || want=403 ;;
      admin) want=2xx ;;
    esac
    if [[ "$want" == 2xx ]]; then [[ "$st" == 2?? ]] && mark=ok || mark=BAD
    else [[ "$st" == "$want" ]] && mark=ok || mark=BAD; fi
    [[ "$mark" == BAD ]] && FAIL=$((FAIL + 1))
    line+="$(printf '%-9s ' "$st/$mark")"
  done
  ROWS=$((ROWS + 1))
  printf '%-7s %-46s %s\n' "$kind" "$method ${path/$AID/:aid}" "$line"
}

# Reads first, then admin routes. Admin runs last inside each row.
sweep read  GET "$A"
sweep read  GET "$A/hub"
sweep read  GET "$A/members"
sweep read  GET "$A/teams"
sweep read  GET "$A/teams/$T1"
sweep read  GET "$A/players"
sweep read  GET "$A/players/$P1"
sweep admin GET "$A/players/import/template"
sweep admin POST "$A/players/import?dryRun=true" "@$FX/template.xlsx"
sweep admin POST "$A/teams" '{"name":"Made By Sweep"}'
sweep admin PATCH "$A/teams/$T1" "{\"version\":$T1V,\"color\":\"#123456\"}"
sweep admin POST "$A/players" '{"name":"Made By Sweep","role":"batter"}'
sweep admin PATCH "$A/players/$P1" '{"version":1,"country":"India"}'
sweep admin POST "$A/members" "{\"email\":\"authz.sweep.$TS@x.test\",\"role\":\"viewer\"}"
sweep admin PATCH "$A/members/$ME" '{"role":"viewer"}'
sweep admin PATCH "$A" "{\"version\":$AVER,\"name\":\"Authz Smoke Cup 2\"}"
sweep admin POST "$A/players/$P3/release"
sweep admin DELETE "$A/players/$P2"
sweep admin DELETE "$A/teams/$T3"
sweep admin DELETE "$A/members/$ME"
sweep admin DELETE "$A"

echo
echo "== authenticated-only routes: no token -> 401"
for r in "POST /auctions" "POST /auctions/join" "GET /me/auctions" "GET /me" "PATCH /me"; do
  set -- $r
  st="$(call "" "$1" "$2" '{}')"
  ROWS=$((ROWS + 1))
  if [[ "$st" == 401 ]]; then printf '%-7s %-46s %s\n' auth "$r" "$st/ok"
  else printf '%-7s %-46s %s\n' auth "$r" "$st/BAD"; FAIL=$((FAIL + 1)); fi
done

echo
echo "rows: $ROWS  mismatches: $FAIL"
[[ "$FAIL" -eq 0 ]]
