#!/usr/bin/env bash
# Smoke test for room recovery and live notifications. This script manages its
# own server (it stops and restarts it): graceful restart, kill -9, a
# simulated Render sleep, GET /live, a REST release and team edit reaching the
# room as teams.updated, and a membership change closing sockets (4409).
#
#   SERVER_LOG=/path/server.log [SMOKE_PORT=8091] [RACE=1] scripts/smoke/live_restart.sh
#
# RACE=1 builds the server with the race detector. The server is started with
# LIVE_ROOM_IDLE_SECONDS=5, APP_ENV=development and MAIL_PROVIDER=log.
set -uo pipefail
cd "$(dirname "$0")"
export SMOKE_PORT="${SMOKE_PORT:-8091}"
export BASE="${BASE:-http://localhost:$SMOKE_PORT}"
export SERVER_LOG="${SERVER_LOG:-$(mktemp)}"
TMP="$(mktemp -d)"
export SERVER_BIN="${SERVER_BIN:-$TMP/server}"
# shellcheck source=lib.sh
source ./lib.sh

WS_PID=""
trap '[[ -n "$WS_PID" ]] && kill "$WS_PID" 2>/dev/null; server_stop -9 2>/dev/null; rm -rf "$TMP" "$WSCLIENT_BIN" "$DBTOOL_BIN"' EXIT

if [[ "${RACE:-}" == 1 ]]; then
  (cd "$ROOT" && go build -race -o "$SERVER_BIN" ./cmd/server) || { echo "FATAL: race build failed" >&2; exit 2; }
fi
IDLE=5
start() { server_start LIVE_ROOM_IDLE_SECONDS=$IDLE 3>&-; } # the server must not hold the fifo open
start
# shellcheck source=live_fixture.sh
source ./live_fixture.sh
export WS_EXPECT_MS="${WS_EXPECT_MS:-8000}"

# One long-running wsclient fed through a fifo, so its sockets survive the
# server restarts. `stage NAME` waits until the client has finished every line
# sent so far (it prints "== NAME" then).
SCN="$TMP/scn"; OUT="$TMP/out"; DUMP="$TMP/dump.jsonl"
mkfifo "$SCN"
wsclient -base "$WS_BASE" -dump "$DUMP" < "$SCN" > "$OUT" 2>&1 &
WS_PID=$!
exec 3>"$SCN"
say() { printf '%s\n' "$@" >&3; }
stage() {
  say "log $1"
  local i
  for i in $(seq 1 900); do grep -q "^== $1\$" "$OUT" && return 0; sleep 0.1; done
  echo "FATAL: wsclient never reached stage $1" >&2; tail -n 5 "$OUT" >&2; exit 2
}
# snapshot_field CONN JQ: the last snapshot CONN received.
snapshot_field() {
  jq -r --arg c "$1" "select(.conn==\$c and .msg.t==\"snapshot\") | .msg$2" "$DUMP" | tail -n 1
}
# play_lot PLAYER: opens a lot for PLAYER with two bids (O1 0.20, O2 0.25).
play_lot() {
  say "send A {\"t\":\"admin\",\"op\":\"next\",\"playerId\":\"$1\",\"ref\":\"n\"}" \
    'expect A ack ref=n ok=true' \
    'expect A lot.opened' \
    'save A LOT data.lot.id' \
    'send O1 {"t":"bid","ref":"b1","lotId":"${LOT}","amount":0.20}' \
    'expect O1 ack ref=b1 ok=true' \
    'expect A bid data.top.amount=0.20' \
    'send O2 {"t":"bid","ref":"b2","lotId":"${LOT}","amount":0.25}' \
    'expect O2 ack ref=b2 ok=true' \
    'expect A bid data.top.amount=0.25'
}
# recovered NAME...: after a restart, reconnects and asserts the lot, top, bids and epoch.
recovered() {
  local n
  for n in "$@"; do say "reconnect $n"; done
  say 'check A data.lot.id=${LOT} data.lot.top.amount=0.25 data.lot.nextMin=0.30 data.lot.bids.1? data.auction.status=live' \
    'check A epoch!=${EPOCH}'
}
# finish_lot: O1 bids 0.30 and A sells the lot to O1's team.
finish_lot() {
  say 'send O1 {"t":"bid","ref":"b3","lotId":"${LOT}","amount":0.30}' \
    'expect O1 ack ref=b3 ok=true' \
    'expect A bid data.top.amount=0.30' \
    'save A B3 data.bid.id' \
    'send A {"t":"admin","op":"sold","lotId":"${LOT}","bidId":"${B3}","ref":"s"}' \
    'expect A ack ref=s ok=true' \
    'expect O1 lot.sold data.teamId=${T1} data.price=0.30'
}

echo "== graceful restart mid-lot"
say 'conn A ${TA} ${AID}' 'conn O1 ${TO1} ${AID}' 'conn O2 ${TO2} ${AID}' 'conn V ${TV} ${AID}' \
  'send A {"t":"admin","op":"goLive","ref":"g"}' 'expect A ack ref=g ok=true'
play_lot "$P1"
say 'save A EPOCH epoch'
stage S1
say 'expect A server.restarting' 'closed A 1001' 'expect O1 server.restarting' 'closed O1 1001'
server_stop
stage S2
start
recovered A O1
stage S3
n="$(snapshot_field A '.data.lot.bids|length')"
[[ "$n" == 2 ]]; check "graceful: snapshot after restart carries 2 bids ($n)" $?
finish_lot
stage S4

echo "== crash (kill -9) mid-lot"
say 'reconnect O2' 'reconnect V'
play_lot "$P4"
say 'save A EPOCH epoch'
stage C1
server_stop -9
sleep 0.5
start
recovered A O1 O2 V
stage C2
n="$(snapshot_field A '.data.lot.bids|length')"
[[ "$n" == 2 ]]; check "crash: snapshot after restart carries 2 bids ($n)" $?
finish_lot
stage C3

echo "== simulated Render sleep with no socket open"
say 'reconnect O2' 'reconnect V'
play_lot "$P6"
say 'drop A' 'drop O1' 'drop O2' 'drop V'
stage R1
LOT_R="$(jq -r 'select(.conn=="A" and .msg.t=="lot.opened") | .msg.data.lot.id' "$DUMP" | tail -n 1)"
server_stop
echo "   server down for 20 s"
sleep 20
start
req GET "/auctions/$AID/teams" "" "$TA" >/dev/null
G0="$(goroutines_settled)"
echo "   baseline goroutines (no room): $G0"
req GET "/auctions/$AID/live" "" "$TV"
expect 200 .data.lot.id "$LOT_R"
expect 200 .data.lot.top.amount 0.25
expect 200 .data.me.canBid false
expect 200 .data.me.role viewer
req GET "/auctions/$AID/live" "" "$TA"
expect 200 .data.me.canAdmin true
req GET "/auctions/$AID/live" "" "$TX"
expect 404
say 'reconnect A' 'reconnect O1' 'reconnect O2' 'reconnect V' \
  'check A data.lot.id=${LOT} data.lot.top.amount=0.25 data.lot.bids.1?' \
  'check V data.lot.id=${LOT} data.lot.top.amount=0.25 data.me.canBid=false'
stage R2

echo "== REST release and team edit reach the room"
req GET "/auctions/$AID/teams/$T1" "" "$TA" >/dev/null
SPENT_BEFORE="$(jq -r '.data.purse.spent * 100 | round' <<<"$LAST_BODY")"
req POST "/auctions/$AID/players/$P1/release" "" "$TA"
expect 200
say 'expect A teams.updated' 'expect O2 teams.updated' 'expect V teams.updated'
stage L1
for c in A O2 V; do
  s="$(jq -r --arg c "$c" --arg t "$T1" 'select(.conn==$c and .msg.t=="teams.updated") | .msg.data.teams[] | select(.id==$t) | .purse.spent * 100 | round' "$DUMP" | tail -n 1)"
  [[ "$s" == $((SPENT_BEFORE - 30)) ]]; check "$c teams.updated: T1 spent $s == $SPENT_BEFORE - 30" $?
done
req GET "/auctions/$AID/teams/$T2" "" "$TA" >/dev/null
VER="$(jq -r .data.version <<<"$LAST_BODY")"
req PATCH "/auctions/$AID/teams/$T2" "{\"version\":$VER,\"name\":\"Royal Strikers Renamed\"}" "$TA"
expect 200
say 'expect O2 teams.updated' 'expect V teams.updated'
stage L2
n="$(jq -r --arg t "$T2" 'select(.conn=="V" and .msg.t=="teams.updated") | .msg.data.teams[] | select(.id==$t) | .name' "$DUMP" | tail -n 1)"
[[ "$n" == "Royal Strikers Renamed" ]]; check "V teams.updated carries the renamed team ($n)" $?

echo "== membership change closes the member's sockets with 4409"
req GET "/auctions/$AID/members" "" "$TA"
MID="$(jq -r --arg u "$UO1" '.data[] | select(.userId==$u) | .id' <<<"$LAST_BODY")"
req PATCH "/auctions/$AID/members/$MID" '{"role":"viewer"}' "$TA"
expect 200
say 'closed O1 4409' 'reconnect O1' \
  'check O1 data.me.role=viewer data.me.canBid=false data.me.teamId=null' \
  'send O1 {"t":"bid","ref":"x","lotId":"${LOT}","amount":0.30}' \
  'expect O1 ack ref=x ok=false error.code=FORBIDDEN' \
  'none A bid 300'
stage M1

echo "== all clients leave; goroutines settle back to the baseline"
say 'close A' 'close O1' 'close O2' 'close V'
stage Z1
sleep $((IDLE + 3))
g="$(goroutines_settled)"
[[ "$g" == "$G0" ]]; check "goroutines back to baseline ($g == $G0)" $?

exec 3>&-
wait "$WS_PID"; WS_PID=""
cat "$OUT"
ws_tally "$OUT"
summary
