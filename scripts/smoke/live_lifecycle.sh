#!/usr/bin/env bash
# Smoke test for the live lifecycle: go live, pause/resume, opening lots in a
# deterministic order, skip, the unsold round and ending the auction.
#
#   SERVER_LOG=/path/server.log BASE=http://localhost:8080 \
#   RESTART_CMD='/path/to/restart-server.sh' scripts/smoke/live_lifecycle.sh
#
# The server must run with APP_ENV=development and MAIL_PROVIDER=log.
# RESTART_CMD stops the running server and starts it again on the same port
# (writing to the same SERVER_LOG); it must return once the server is started.
set -uo pipefail
cd "$(dirname "$0")"
# shellcheck source=lib.sh
source ./lib.sh
# shellcheck source=live_fixture.sh
source ./live_fixture.sh

: "${RESTART_CMD:?set RESTART_CMD to a command that restarts the server}"
TMP="$(mktemp -d)"
trap 'rm -rf "$TMP" "$WSCLIENT_BIN"' EXIT

restart_server() {
  "$RESTART_CMD" >/dev/null 2>&1 || { echo "FATAL: restart failed" >&2; exit 2; }
  for _ in $(seq 1 100); do
    curl -fsS "$BASE/healthz" >/dev/null 2>&1 && return 0
    sleep 0.2
  done
  echo "FATAL: server did not come back" >&2
  exit 2
}

# dumped DUMPFILE CONN TYPE PATH: PATH of the last TYPE message CONN received.
dumped() {
  jq -r --arg c "$2" --arg t "$3" "select(.conn==\$c and .msg.t==\$t) | .msg$4" "$1" | tail -n 1
}

echo "== not ready: one team"
req POST /auctions '{"name":"Lifecycle Tiny League","kind":"fantasy","rules":{"purse":2,"basePrice":0.2,"squadMin":3,"squadMax":4,"overseasMax":1}}' "$TA" >/dev/null
[[ "$LAST_STATUS" == 201 ]] || { echo "FATAL: create auction: $LAST_BODY" >&2; exit 2; }
AID2="$(jq -r .data.id <<<"$LAST_BODY")"
req POST "/auctions/$AID2/teams" '{"name":"Solo XI"}' "$TA" >/dev/null
req POST "/auctions/$AID2/players" '{"name":"Solo Player","role":"batter","set":"Marquee","overseas":false,"basePrice":0.2}' "$TA" >/dev/null
[[ "$LAST_STATUS" == 201 ]] || { echo "FATAL: create player: $LAST_BODY" >&2; exit 2; }
PS="$(jq -r .data.id <<<"$LAST_BODY")"
export AID2 PS
ws_run <(cat <<'EOF'
conn A ${TA} ${AID2}
send A {"t":"admin","op":"goLive","ref":"nr1"}
expect A ack ref=nr1 ok=false error.code=NOT_READY
EOF
)

echo "== a second team makes it ready (the room reads fresh counts); the sole player sold, so next auto-ends"
req POST "/auctions/$AID2/teams" '{"name":"Duo XI"}' "$TA" >/dev/null
[[ "$LAST_STATUS" == 201 ]] || { echo "FATAL: create team: $LAST_BODY" >&2; exit 2; }
dbtool set players "$PS" '{"status":"sold"}' >/dev/null
ws_run <(cat <<'EOF'
conn A ${TA} ${AID2}
send A {"t":"admin","op":"goLive","ref":"g"}
expect A ack ref=g ok=true
expect A auction.live
send A {"t":"admin","op":"next","ref":"n"}
expect A ack ref=n ok=true
expect A auction.ended data.auto=true
EOF
)
req GET "/auctions/$AID2" "" "$TA"; expect 200 .data.status completed

echo "== status gates"
ws_run <(cat <<'EOF'
conn A ${TA} ${AID}
conn O1 ${TO1} ${AID}
send O1 {"t":"admin","op":"goLive","ref":"f1"}
expect O1 ack ref=f1 ok=false error.code=FORBIDDEN
send A {"t":"admin","op":"next","ref":"d1"}
expect A ack ref=d1 ok=false error.code=NOT_LIVE
EOF
)

echo "== go live"
ws_run <(cat <<'EOF'
conn A ${TA} ${AID}
conn A2 ${TA2} ${AID}
conn O1 ${TO1} ${AID}
conn V ${TV} ${AID}
send A {"t":"admin","op":"goLive","ref":"g1"}
expect A ack ref=g1 ok=true
expect A auction.live data.wentLiveAt?
expect A2 auction.live
expect O1 auction.live
expect V auction.live
send A2 {"t":"admin","op":"goLive","ref":"g2"}
expect A2 ack ref=g2 ok=true dup=true
none A auction.live
EOF
)
req GET "/auctions/$AID" "" "$TA"
expect 200 .data.status live
expect 200 '.data.wentLiveAt != null' true
VER="$(jq -r .data.version <<<"$LAST_BODY")"
req PATCH "/auctions/$AID" "{\"version\":$VER,\"rules\":{\"purse\":3}}" "$TA"
expect 422 .error.code RULES_LOCKED

echo "== first lot"
DUMP="$TMP/d1.jsonl"
ws_run <(cat <<'EOF'
conn A ${TA} ${AID}
conn A2 ${TA2} ${AID}
conn O1 ${TO1} ${AID}
conn V ${TV} ${AID}
send A {"t":"admin","op":"next","ref":"n1"}
expect A ack ref=n1 ok=true
expect A lot.opened data.lot.lotNo=1 data.lot.status=open data.lot.nextMin=0.20 data.lot.round=main data.teams.0.maxBid?
expect A2 lot.opened data.lot.lotNo=1
expect O1 lot.opened
expect V lot.opened
send A {"t":"admin","op":"next","ref":"n2"}
expect A ack ref=n2 ok=false error.code=LOT_OPEN
EOF
) -dump "$DUMP"
PA="$(dumped "$DUMP" A lot.opened .data.lot.player.id)"
echo "   first player $PA"
[[ "$PA" == "$P1" || "$PA" == "$P2" || "$PA" == "$P3" ]]; check "first lot is a Marquee player" $?
req GET "/auctions/$AID/players?status=onBlock" "" "$TA"
expect 200 '.data | length' 1
expect 200 '.data[0].id' "$PA"

echo "== skip, clear skipped, restart: the order is deterministic"
export PA
ws_run <(cat <<'EOF'
conn A ${TA} ${AID}
send A {"t":"admin","op":"skip","ref":"s1"}
expect A ack ref=s1 ok=true
expect A lot.skipped data.playerId=${PA}
EOF
)
req GET "/auctions/$AID/players?status=upcoming" "" "$TA"
expect 200 '.data | length' 8
dbtool set auctions "$AID" '{"liveState.skipped":[]}' >/dev/null
restart_server
ws_run <(cat <<'EOF'
conn A ${TA} ${AID}
send A {"t":"admin","op":"next","ref":"c1"}
expect A ack ref=c1 ok=true
expect A lot.opened data.lot.player.id=${PA}
send A {"t":"admin","op":"skip","ref":"c1s"}
expect A ack ref=c1s ok=true
expect A lot.skipped
send A {"t":"admin","op":"next","ref":"c2"}
expect A ack ref=c2 ok=true
expect A lot.opened data.lot.player.set=Marquee data.lot.player.id!=${PA}
save A PB data.lot.player.id
send A {"t":"admin","op":"skip","ref":"c2s"}
expect A lot.skipped
send A {"t":"admin","op":"next","ref":"c3"}
expect A lot.opened data.lot.player.set=Marquee data.lot.player.id!=${PA} data.lot.player.id!=${PB}
send A {"t":"admin","op":"skip","ref":"c3s"}
expect A lot.skipped
log all Marquee offered; skipped players stay back while others are upcoming
send A {"t":"admin","op":"next","ref":"c4"}
expect A lot.opened data.lot.player.set!=Marquee
EOF
)

echo "== pause and resume with a lot open"
ws_run <(cat <<'EOF'
conn A ${TA} ${AID}
conn V ${TV} ${AID}
send A {"t":"admin","op":"pause","ref":"p1"}
expect A ack ref=p1 ok=true
expect V lot.paused data.pausedAt?
send A {"t":"admin","op":"pause","ref":"p2"}
expect A ack ref=p2 ok=true dup=true
send A {"t":"admin","op":"next","ref":"pn"}
expect A ack ref=pn ok=false error.code=AUCTION_PAUSED
send A {"t":"admin","op":"resume","ref":"r1"}
expect A ack ref=r1 ok=true
expect V lot.resumed
send A {"t":"admin","op":"skip","ref":"r1s"}
expect A ack ref=r1s ok=true
expect A lot.skipped
EOF
)

echo "== random, and an explicit pick of an unsold player (skip restores it, before and after a restart)"
ws_run <(cat <<'EOF'
conn A ${TA} ${AID}
send A {"t":"admin","op":"random","ref":"rd1"}
expect A ack ref=rd1 ok=true
expect A lot.opened data.lot.status=open
send A {"t":"admin","op":"skip","ref":"rd2"}
expect A ack ref=rd2 ok=true
expect A lot.skipped
EOF
)
dbtool set players "$P8" '{"status":"unsold"}' >/dev/null
dbtool set auctions "$AID" '{"counts.unsold":1}' >/dev/null
ws_run <(cat <<'EOF'
conn A ${TA} ${AID}
send A {"t":"admin","op":"next","playerId":"${P8}","ref":"x1"}
expect A ack ref=x1 ok=true
expect A lot.opened data.lot.player.id=${P8}
EOF
)
req GET "/auctions/$AID" "" "$TA"; expect 200 .data.counts.unsold 0
req GET "/auctions/$AID/players?status=onBlock" "" "$TA"; expect 200 '.data[0].id' "$P8"
ws_run <(cat <<'EOF'
conn A ${TA} ${AID}
send A {"t":"admin","op":"skip","ref":"x2"}
expect A ack ref=x2 ok=true
expect A lot.skipped data.playerId=${P8}
EOF
)
req GET "/auctions/$AID/players?status=unsold" "" "$TA"; expect 200 '[.data[].id] == ["'"$P8"'"]' true
req GET "/auctions/$AID" "" "$TA"; expect 200 .data.counts.unsold 1
ws_run <(cat <<'EOF'
conn A ${TA} ${AID}
send A {"t":"admin","op":"next","playerId":"${P8}","ref":"x3"}
expect A ack ref=x3 ok=true
expect A lot.opened data.lot.player.id=${P8}
EOF
)
restart_server
ws_run <(cat <<'EOF'
conn A ${TA} ${AID}
send A {"t":"admin","op":"skip","ref":"x4"}
expect A ack ref=x4 ok=true
expect A lot.skipped data.playerId=${P8}
EOF
)
req GET "/auctions/$AID/players?status=unsold" "" "$TA"; expect 200 '[.data[].id] == ["'"$P8"'"]' true
req GET "/auctions/$AID" "" "$TA"; expect 200 .data.counts.unsold 1
dbtool set players "$P7" '{"status":"sold"}' >/dev/null
ws_run <(cat <<'EOF'
conn A ${TA} ${AID}
send A {"t":"admin","op":"next","playerId":"${P7}","ref":"x5"}
expect A ack ref=x5 ok=false error.code=CONFLICT
EOF
)
dbtool set players "$P7" '{"status":"upcoming"}' >/dev/null

echo "== unsold round"
for p in P1 P2 P3 P4 P5 P6 P7 P8; do dbtool set players "${!p}" '{"status":"unsold"}' >/dev/null; done
dbtool set auctions "$AID" '{"counts.unsold":8}' >/dev/null
ws_run <(cat <<'EOF'
conn A ${TA} ${AID}
conn V ${TV} ${AID}
send A {"t":"admin","op":"next","ref":"u1"}
expect A ack ref=u1 ok=false error.code=NO_PLAYERS
send A {"t":"admin","op":"unsoldRound","ref":"u2"}
expect A ack ref=u2 ok=true
expect V round.unsold data.count=8
send A {"t":"admin","op":"unsoldRound","ref":"u3"}
expect A ack ref=u3 ok=false error.code=CONFLICT
send A {"t":"admin","op":"next","ref":"u4"}
expect A ack ref=u4 ok=true
expect A lot.opened data.lot.round=unsold
send A {"t":"admin","op":"end","ref":"e1"}
expect A ack ref=e1 ok=false error.code=LOT_OPEN
send A {"t":"admin","op":"skip","ref":"u5"}
expect A ack ref=u5 ok=true
expect A lot.skipped
send A {"t":"admin","op":"end","ref":"e2"}
expect A ack ref=e2 ok=true
expect V auction.ended
send A {"t":"admin","op":"end","ref":"e3"}
expect A ack ref=e3 ok=true dup=true
send A {"t":"admin","op":"next","ref":"e4"}
expect A ack ref=e4 ok=false error.code=NOT_LIVE
EOF
)
req GET "/auctions/$AID" "" "$TA"; expect 200 .data.status completed
sleep 3 # activity entries are written after the broadcast, on the room tick
req GET "/auctions/$AID/hub" "" "$TA"
for t in auction.live auction.paused auction.resumed auction.unsold_round auction.ended; do
  expect 200 "[.data.activity[].type] | index(\"$t\") != null" true
done
expect 200 '[.data.activity[] | select(.type=="auction.live")][0].actorName' "Live Admin"

summary
