#!/usr/bin/env bash
# Shared live-room fixture. Source it after lib.sh; do not execute it.
#
# Signs in A (admin), A2 (second admin), O1, O2 (owners of T1 "Thunder XI" and
# T2 "Royal Strikers"), V (viewer) and X (outsider), and creates auction $AID:
#   rules purse 2, basePrice 0.2, squadMin 3, squadMax 4, overseasMax 1,
#   bidMode both, default increments
#   players P1..P8: sets Marquee (P1-P3) and Set 2 (P4-P8), P2 and P5 overseas,
#   all base price 0.2
# Exports tokens TA TA2 TO1 TO2 TV TX, user ids UA UA2 UO1 UO2 UV UX and ids
# AID T1 T2 P1..P8.

: "${SERVER_LOG:?set SERVER_LOG to the file the server output is teed into}"

fixture_fail() { echo "FATAL: live fixture: $*" >&2; exit 2; }

LIVE_TS="${LIVE_TS:-$(date +%s%N)}"

fixture_user() { # fixture_user KEY NAME -> sets TOKEN, USER_ID
  login "smoke.live.$1.$LIVE_TS@example.com" >/dev/null
  req PATCH /me "{\"name\":\"$2\"}" "$TOKEN" >/dev/null
  [[ "$LAST_STATUS" == 200 ]] || fixture_fail "PATCH /me for $1 returned $LAST_STATUS"
}

echo "== live fixture: sign in A, A2, O1, O2, V, X"
fixture_user a "Live Admin";    TA="$TOKEN";  UA="$USER_ID"
fixture_user a2 "Live Admin Two"; TA2="$TOKEN"; UA2="$USER_ID"
fixture_user o1 "Owner One";    TO1="$TOKEN"; UO1="$USER_ID"
fixture_user o2 "Owner Two";    TO2="$TOKEN"; UO2="$USER_ID"
fixture_user v "Viewer Vee";    TV="$TOKEN";  UV="$USER_ID"
fixture_user x "Outsider Ex";   TX="$TOKEN";  UX="$USER_ID"

echo "== live fixture: auction, teams, members, players"
req POST /auctions '{"name":"Live Smoke League","kind":"fantasy","rules":{"purse":2,"basePrice":0.2,"squadMin":3,"squadMax":4,"overseasMax":1,"bidMode":"both"}}' "$TA" >/dev/null
[[ "$LAST_STATUS" == 201 ]] || fixture_fail "create auction returned $LAST_STATUS: $LAST_BODY"
AID="$(jq -r .data.id <<<"$LAST_BODY")"
CODE="$(jq -r .data.code <<<"$LAST_BODY")"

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

fixture_player() { # fixture_player N SET OVERSEAS
  req POST "/auctions/$AID/players" "{\"name\":\"Live Player $1\",\"role\":\"batter\",\"set\":\"$2\",\"overseas\":$3,\"basePrice\":0.2}" "$TA" >/dev/null
  [[ "$LAST_STATUS" == 201 ]] || fixture_fail "create P$1 returned $LAST_STATUS: $LAST_BODY"
  jq -r .data.id <<<"$LAST_BODY"
}
P1="$(fixture_player 1 Marquee false)"
P2="$(fixture_player 2 Marquee true)"
P3="$(fixture_player 3 Marquee false)"
P4="$(fixture_player 4 "Set 2" false)"
P5="$(fixture_player 5 "Set 2" true)"
P6="$(fixture_player 6 "Set 2" false)"
P7="$(fixture_player 7 "Set 2" false)"
P8="$(fixture_player 8 "Set 2" false)"
for p in P1 P2 P3 P4 P5 P6 P7 P8; do
  [[ "${!p}" =~ ^[0-9a-f]{24}$ ]] || fixture_fail "player $p was not created"
done

export TA TA2 TO1 TO2 TV TX UA UA2 UO1 UO2 UV UX AID T1 T2 P1 P2 P3 P4 P5 P6 P7 P8
echo "   live fixture ready: AID=$AID T1=$T1 T2=$T2"
