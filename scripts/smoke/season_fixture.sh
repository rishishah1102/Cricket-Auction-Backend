#!/usr/bin/env bash
# Shared season fixture. Source it after lib.sh; do not execute it.
#
# Signs in A (admin), A2 (admin), O1 and O2 (owners of T1 and T2), V (viewer)
# and X (outsider). Creates fantasy auction $AID and local auction $LAID (A is
# its admin), then adds the players of fixtures/cricbuzz/players.json to $AID
# and puts two "sold" squads of 14 on T1 and T2 (file order: first 14 to T1,
# next 14 to T2, the last 2 stay upcoming).
#
# Needs SERVER_LOG and a running server. Exports tokens TA TA2 TO1 TO2 TV TX,
# ids AID LAID T1 T2, player ids P_<Name_With_Underscores> (for example
# P_Surya_Yadav), valid XIs XI1 and XI2 (JSON arrays of player ids), M1 and M2
# (recorded match ids) and CB_DIR (a private copy of the Cricbuzz fixtures).

: "${SERVER_LOG:?set SERVER_LOG to the file the server output is teed into}"

fixture_fail() { echo "FATAL: season fixture: $*" >&2; exit 2; }

SEASON_TS="${SEASON_TS:-$(date +%s%N)}"
CB_SRC="$ROOT/scripts/smoke/fixtures/cricbuzz"
M1=164401
M2=164681
if [[ -z "${CB_DIR:-}" ]]; then
  CB_DIR="$(mktemp -d)"
  cp "$CB_SRC"/*.json "$CB_DIR"/
fi

fixture_user() { # fixture_user KEY NAME -> sets TOKEN, USER_ID
  login "smoke.season.$1.$SEASON_TS@example.com" >/dev/null
  req PATCH /me "{\"name\":\"$2\"}" "$TOKEN" >/dev/null
  [[ "$LAST_STATUS" == 200 ]] || fixture_fail "PATCH /me for $1 returned $LAST_STATUS"
}

echo "== season fixture: sign in A, A2, O1, O2, V, X"
fixture_user a "Season Admin";      TA="$TOKEN"
fixture_user a2 "Season Admin Two"; TA2="$TOKEN"
fixture_user o1 "Owner One";        TO1="$TOKEN"
fixture_user o2 "Owner Two";        TO2="$TOKEN"
fixture_user v "Viewer Vee";        TV="$TOKEN"
fixture_user x "Outsider Ex";       TX="$TOKEN"

echo "== season fixture: auctions, teams, members"
req POST /auctions '{"name":"Season Smoke League","kind":"fantasy","rules":{"purse":500,"basePrice":0.2,"squadMin":11,"squadMax":15,"overseasMax":6,"bidMode":"both"}}' "$TA" >/dev/null
[[ "$LAST_STATUS" == 201 ]] || fixture_fail "create fantasy auction returned $LAST_STATUS: $LAST_BODY"
AID="$(jq -r .data.id <<<"$LAST_BODY")"
CODE="$(jq -r .data.code <<<"$LAST_BODY")"
req POST /auctions '{"name":"Season Local League","kind":"local"}' "$TA" >/dev/null
[[ "$LAST_STATUS" == 201 ]] || fixture_fail "create local auction returned $LAST_STATUS: $LAST_BODY"
LAID="$(jq -r .data.id <<<"$LAST_BODY")"

req POST "/auctions/$AID/teams" '{"name":"Thunder XI"}' "$TA" >/dev/null
[[ "$LAST_STATUS" == 201 ]] || fixture_fail "create T1 returned $LAST_STATUS: $LAST_BODY"
T1="$(jq -r .data.id <<<"$LAST_BODY")"
req POST "/auctions/$AID/teams" '{"name":"Royal Strikers"}' "$TA" >/dev/null
[[ "$LAST_STATUS" == 201 ]] || fixture_fail "create T2 returned $LAST_STATUS: $LAST_BODY"
T2="$(jq -r .data.id <<<"$LAST_BODY")"

fixture_member() { # fixture_member TOKEN BODY
  req POST /auctions/join "{\"code\":\"$CODE\"}" "$1" >/dev/null
  [[ "$LAST_STATUS" == 200 ]] || fixture_fail "join returned $LAST_STATUS: $LAST_BODY"
  local mid
  mid="$(jq -r .data.memberId <<<"$LAST_BODY")"
  if [[ -n "$2" ]]; then
    req PATCH "/auctions/$AID/members/$mid" "$2" "$TA" >/dev/null
    [[ "$LAST_STATUS" == 200 ]] || fixture_fail "member update returned $LAST_STATUS: $LAST_BODY"
  fi
}
fixture_member "$TA2" '{"role":"admin"}'
fixture_member "$TO1" "{\"role\":\"owner\",\"teamId\":\"$T1\"}"
fixture_member "$TO2" "{\"role\":\"owner\",\"teamId\":\"$T2\"}"
fixture_member "$TV" ""

echo "== season fixture: players from players.json"
declare -A SEASON_PID=()
NPLAYERS="$(jq length "$CB_SRC/players.json")"
for ((i = 0; i < NPLAYERS; i++)); do
  body="$(jq -c ".[$i] | {name, role, realTeam, overseas, set: \"Season\"} + (if .cricbuzzName then {cricbuzzName} else {} end)" "$CB_SRC/players.json")"
  req POST "/auctions/$AID/players" "$body" "$TA" >/dev/null
  [[ "$LAST_STATUS" == 201 ]] || fixture_fail "create player $i returned $LAST_STATUS: $LAST_BODY"
  name="$(jq -r ".[$i].name" "$CB_SRC/players.json")"
  id="$(jq -r .data.id <<<"$LAST_BODY")"
  [[ "$id" =~ ^[0-9a-f]{24}$ ]] || fixture_fail "player $name has no id"
  SEASON_PID["$name"]="$id"
  var="P_$(tr -c 'A-Za-z0-9\n' '_' <<<"$name")"
  printf -v "$var" '%s' "$id"
  export "${var?}"
done

echo "== season fixture: two sold squads of 14"
sell_squad() { # sell_squad TEAM_ID FROM TO
  local team="$1" from="$2" to="$3" i id
  for ((i = from; i < to; i++)); do
    id="${SEASON_PID[$(jq -r ".[$i].name" "$CB_SRC/players.json")]}"
    dbtool set players "$id" "{\"status\":\"sold\",\"sale\":{\"teamId\":{\"\$oid\":\"$team\"},\"price\":2000,\"lotId\":{\"\$oid\":\"000000000000000000000000\"},\"soldAt\":{\"\$date\":\"2026-01-01T00:00:00Z\"}}}" >/dev/null \
      || fixture_fail "sell player $i failed"
  done
  local inc
  inc="$(jq -c "[.[$from:$to][]] | {
    \"squad.count\": length,
    \"squad.overseas\": (map(select(.overseas)) | length),
    \"squad.bat\": (map(select(.role==\"batter\")) | length),
    \"squad.bowl\": (map(select(.role==\"bowler\")) | length),
    \"squad.ar\": (map(select(.role==\"allrounder\")) | length),
    \"squad.wk\": (map(select(.role==\"keeper\")) | length),
    \"purse.spent\": (length * 2000)
  }" "$CB_SRC/players.json")"
  dbtool inc teams "$team" "$inc" >/dev/null || fixture_fail "squad counters for $team failed"
}
sell_squad "$T1" 0 14
sell_squad "$T2" 14 28

# xi FROM TO EXCLUDED_NAME...: a JSON array of the squad's ids minus the excluded names.
xi() {
  local from="$1" to="$2" i name ex skip out=()
  shift 2
  for ((i = from; i < to; i++)); do
    name="$(jq -r ".[$i].name" "$CB_SRC/players.json")"
    skip=0
    for ex in "$@"; do [[ "$ex" == "$name" ]] && skip=1; done
    [[ "$skip" == 0 ]] && out+=("${SEASON_PID[$name]}")
  done
  printf '%s\n' "${out[@]}" | jq -R . | jq -sc .
}
# XI1: 2 BAT, 2 WK, 3 AR, 4 BOWL, 3 overseas. XI2: 2 BAT, 2 WK, 3 AR, 4 BOWL, 2 overseas.
XI1="$(xi 0 14 "Tanay Thyagarajan" "Chama V Milind" "Tanmay Agarwal")"
XI2="$(xi 14 28 "Pranav Arya" "Anmolpreet Singh" "Sukhdeep Bajwa")"
[[ "$(jq length <<<"$XI1")" == 11 && "$(jq length <<<"$XI2")" == 11 ]] || fixture_fail "XI sizes are wrong"

export TA TA2 TO1 TO2 TV TX AID LAID T1 T2 XI1 XI2 M1 M2 CB_DIR
echo "   season fixture ready: AID=$AID LAID=$LAID T1=$T1 T2=$T2 CB_DIR=$CB_DIR"
