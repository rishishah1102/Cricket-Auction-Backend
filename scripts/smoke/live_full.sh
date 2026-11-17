#!/usr/bin/env bash
# Smoke test for a whole live auction plus the call-minutes meter and a leak
# sweep. It runs the fixture auction end to end over WebSocket:
#   go live -> 8 players through bids from both owners and the admin
#   (5 sold, 3 unsold, with one undo bid, one undo sale and one skip)
#   -> unsold round (the 3 sold) -> next auto-ends the auction
# then checks, over REST, that purses, squads and counts agree with the sold
# players, that nothing is left on the block or in an open lot, and that every
# connection saw contiguous seq numbers (wsclient fails on a gap).
#
# Leak sweep: the server's goroutine count is read before the first run; after
# every socket is closed and the idle rooms have exited it must be the same,
# and a second full run in a fresh auction must end at the same count. The
# server's resident memory is printed after each run and must not grow by more
# than 30 MB between the two runs.
#
# The usage section (skip it with SKIP_USAGE=1; it takes about 4 minutes) has
# two users send call on:true, waits 125 s and reads GET /live/media/usage:
# the primary project's minutes must have grown by 4 or 5, then call off
# (and a dropped socket) must stop the meter. It needs the LiveKit keys in .env.
#
# This script manages its own server:
#   [SMOKE_PORT=8095] [RACE=1] [SKIP_USAGE=1] scripts/smoke/live_full.sh
set -uo pipefail
cd "$(dirname "$0")"
export SMOKE_PORT="${SMOKE_PORT:-8095}"
export BASE="${BASE:-http://localhost:$SMOKE_PORT}"
export SERVER_LOG="${SERVER_LOG:-$(mktemp)}"
TMP="$(mktemp -d)"
export SERVER_BIN="${SERVER_BIN:-$TMP/server}"
# shellcheck source=lib.sh
source ./lib.sh

WS_PID=""
trap '[[ -n "$WS_PID" ]] && kill "$WS_PID" 2>/dev/null; server_stop -9 2>/dev/null; rm -rf "$TMP" "$WSCLIENT_BIN" "$DBTOOL_BIN"' EXIT

# Sold and undo-sale are Mongo transactions; against a remote Atlas they can
# take a few seconds.
export WS_EXPECT_MS="${WS_EXPECT_MS:-8000}"
IDLE=5

if [[ "${RACE:-}" == 1 ]]; then
  (cd "$ROOT" && go build -race -o "$SERVER_BIN" ./cmd/server) || { echo "FATAL: race build failed" >&2; exit 2; }
fi
server_start LIVE_ROOM_IDLE_SECONDS=$IDLE 3>&-

# rss_mb: resident memory of the server in MB.
rss_mb() { awk '/^VmRSS:/ {printf "%d", $2 / 1024}' "/proc/$SERVER_PID/status"; }

# hundredths JSON_NUMBER: crore amount as integer hundredths.
hundredths() { jq -n --argjson v "$1" '$v * 100 | round'; }

# consistent TEAM LABEL: purse.spent, squad.count and squad.overseas of the
# team equal the sums over its sold players.
consistent() {
  local team="$1" label="$2" spent count ovs psum pcount povs
  req GET "/auctions/$AID/teams/$team" "" "$TA" >/dev/null
  spent="$(hundredths "$(jq -r .data.purse.spent <<<"$LAST_BODY")")"
  count="$(jq -r .data.squad.count <<<"$LAST_BODY")"
  ovs="$(jq -r .data.squad.overseas <<<"$LAST_BODY")"
  req GET "/auctions/$AID/players?teamId=$team&status=sold" "" "$TA" >/dev/null
  psum="$(jq -r '[.data[].sale.price * 100 | round] | add // 0' <<<"$LAST_BODY")"
  pcount="$(jq -r '.data | length' <<<"$LAST_BODY")"
  povs="$(jq -r '[.data[] | select(.overseas)] | length' <<<"$LAST_BODY")"
  [[ "$spent" == "$psum" && "$count" == "$pcount" && "$ovs" == "$povs" ]]
  check "$label: team spent=$spent count=$count overseas=$ovs == players sum=$psum count=$pcount overseas=$povs" $?
}

# run_auction LABEL: a fresh fixture auction, auctioned from go live to the end.
run_auction() {
  local label="$1" d="$TMP/full-$1.jsonl"
  echo "== $label: fixture"
  LIVE_TS="$(date +%s%N)"
  # shellcheck source=live_fixture.sh
  source ./live_fixture.sh

  echo "== $label: the auction, goLive to auto-end"
  ws_run <(cat <<'EOF'
conn A ${TA} ${AID}
conn O1 ${TO1} ${AID}
conn O2 ${TO2} ${AID}
conn V ${TV} ${AID}
send A {"t":"admin","op":"goLive","ref":"g"}
expect A ack ref=g ok=true
expect A auction.live
expect V auction.live

log == P1: owner O1 0.20, owner O2 0.25, admin for T1 0.30 -> sold to T1 (mixed sources)
send A {"t":"admin","op":"next","playerId":"${P1}","ref":"n1"}
expect A ack ref=n1 ok=true
expect A lot.opened data.lot.round=main
save A L1 data.lot.id
send O1 {"t":"bid","ref":"b1","lotId":"${L1}","amount":0.20}
expect O1 ack ref=b1 ok=true
expect A bid data.top.amount=0.20 data.bid.source?
send O2 {"t":"bid","ref":"b2","lotId":"${L1}","amount":0.25}
expect O2 ack ref=b2 ok=true
expect A bid data.top.amount=0.25
send A {"t":"bid","ref":"b3","lotId":"${L1}","teamId":"${T1}","amount":0.30}
expect A ack ref=b3 ok=true
expect A bid data.top.amount=0.30 data.top.teamId=${T1}
save A B data.bid.id
send A {"t":"admin","op":"sold","lotId":"${L1}","bidId":"${B}","ref":"s1"}
expect A ack ref=s1 ok=true
expect A lot.sold data.teamId=${T1} data.price=0.30 data.counts.sold=1
expect V lot.sold data.price=0.30

log == P2 (overseas): O2 0.20 sold to T2, undo sale, sold again
send A {"t":"admin","op":"next","playerId":"${P2}","ref":"n2"}
expect A ack ref=n2 ok=true
expect A lot.opened
save A L2 data.lot.id
send O2 {"t":"bid","ref":"b4","lotId":"${L2}","amount":0.20}
expect O2 ack ref=b4 ok=true
expect A bid data.top.amount=0.20
save A B data.bid.id
send A {"t":"admin","op":"sold","lotId":"${L2}","bidId":"${B}","ref":"s2"}
expect A ack ref=s2 ok=true
expect A lot.sold data.teamId=${T2} data.counts.sold=2
send A {"t":"admin","op":"undoSale","lotId":"${L2}","ref":"us"}
expect A ack ref=us ok=true
expect A sale.undone
send A {"t":"admin","op":"sold","lotId":"${L2}","bidId":"${B}","ref":"s2b"}
expect A ack ref=s2b ok=true
expect A lot.sold data.teamId=${T2} data.price=0.20 data.counts.sold=2

log == P3: O1 0.20, O2 0.25, admin undoes O2's bid, sold to T1 at 0.20
send A {"t":"admin","op":"next","playerId":"${P3}","ref":"n3"}
expect A ack ref=n3 ok=true
expect A lot.opened
save A L3 data.lot.id
send O1 {"t":"bid","ref":"b5","lotId":"${L3}","amount":0.20}
expect O1 ack ref=b5 ok=true
expect A bid data.top.amount=0.20
save A B data.bid.id
send O2 {"t":"bid","ref":"b6","lotId":"${L3}","amount":0.25}
expect O2 ack ref=b6 ok=true
expect A bid data.top.amount=0.25
send A {"t":"admin","op":"undo","lotId":"${L3}","ref":"ub"}
expect A ack ref=ub ok=true
expect A bid.undone data.top.amount=0.20
send A {"t":"admin","op":"sold","lotId":"${L3}","bidId":"${B}","ref":"s3"}
expect A ack ref=s3 ok=true
expect A lot.sold data.teamId=${T1} data.price=0.20 data.counts.sold=3

log == P4: O2 0.20 sold to T2
send A {"t":"admin","op":"next","playerId":"${P4}","ref":"n4"}
expect A ack ref=n4 ok=true
expect A lot.opened
save A L4 data.lot.id
send O2 {"t":"bid","ref":"b7","lotId":"${L4}","amount":0.20}
expect O2 ack ref=b7 ok=true
expect A bid data.top.amount=0.20
save A B data.bid.id
send A {"t":"admin","op":"sold","lotId":"${L4}","bidId":"${B}","ref":"s4"}
expect A ack ref=s4 ok=true
expect A lot.sold data.teamId=${T2} data.counts.sold=4

log == P5 (overseas): admin for T1 0.20 sold to T1
send A {"t":"admin","op":"next","playerId":"${P5}","ref":"n5"}
expect A ack ref=n5 ok=true
expect A lot.opened
save A L5 data.lot.id
send A {"t":"bid","ref":"b8","lotId":"${L5}","teamId":"${T1}","amount":0.20}
expect A ack ref=b8 ok=true
expect A bid data.top.amount=0.20
save A B data.bid.id
send A {"t":"admin","op":"sold","lotId":"${L5}","bidId":"${B}","ref":"s5"}
expect A ack ref=s5 ok=true
expect A lot.sold data.teamId=${T1} data.counts.sold=5

log == P6, P7 unsold; P8 skipped, reopened, unsold
send A {"t":"admin","op":"next","playerId":"${P6}","ref":"n6"}
expect A ack ref=n6 ok=true
expect A lot.opened
save A L6 data.lot.id
send A {"t":"admin","op":"unsold","lotId":"${L6}","ref":"u6"}
expect A ack ref=u6 ok=true
expect A lot.unsold data.counts.unsold=1
send A {"t":"admin","op":"next","playerId":"${P7}","ref":"n7"}
expect A ack ref=n7 ok=true
expect A lot.opened
save A L7 data.lot.id
send A {"t":"admin","op":"unsold","lotId":"${L7}","ref":"u7"}
expect A ack ref=u7 ok=true
expect A lot.unsold data.counts.unsold=2
send A {"t":"admin","op":"next","playerId":"${P8}","ref":"n8"}
expect A ack ref=n8 ok=true
expect A lot.opened
send A {"t":"admin","op":"skip","ref":"sk"}
expect A ack ref=sk ok=true
expect A lot.skipped data.playerId=${P8}
send A {"t":"admin","op":"next","ref":"n8b"}
expect A ack ref=n8b ok=true
expect A lot.opened
save A L8 data.lot.id
check A data.lot.player.id=${P8}
send A {"t":"admin","op":"unsold","lotId":"${L8}","ref":"u8"}
expect A ack ref=u8 ok=true
expect A lot.unsold data.counts.unsold=3

log == main list done: next asks for the unsold round, which re-queues the 3
send A {"t":"admin","op":"next","ref":"nx"}
expect A ack ref=nx ok=false error.code=NO_PLAYERS
send A {"t":"admin","op":"unsoldRound","ref":"ur"}
expect A ack ref=ur ok=true
expect A round.unsold data.count=3
expect V round.unsold

log == unsold round: P6 to T2 (O2), P7 to T1 (admin), P8 to T2 (O2)
send A {"t":"admin","op":"next","playerId":"${P6}","ref":"r6"}
expect A ack ref=r6 ok=true
expect A lot.opened data.lot.round=unsold
save A L6 data.lot.id
send O2 {"t":"bid","ref":"rb6","lotId":"${L6}","amount":0.20}
expect O2 ack ref=rb6 ok=true
expect A bid data.top.amount=0.20
save A B data.bid.id
send A {"t":"admin","op":"sold","lotId":"${L6}","bidId":"${B}","ref":"rs6"}
expect A ack ref=rs6 ok=true
expect A lot.sold data.teamId=${T2} data.counts.sold=6
send A {"t":"admin","op":"next","playerId":"${P7}","ref":"r7"}
expect A ack ref=r7 ok=true
expect A lot.opened data.lot.round=unsold
save A L7 data.lot.id
send A {"t":"bid","ref":"rb7","lotId":"${L7}","teamId":"${T1}","amount":0.20}
expect A ack ref=rb7 ok=true
expect A bid data.top.amount=0.20
save A B data.bid.id
send A {"t":"admin","op":"sold","lotId":"${L7}","bidId":"${B}","ref":"rs7"}
expect A ack ref=rs7 ok=true
expect A lot.sold data.teamId=${T1} data.counts.sold=7
send A {"t":"admin","op":"next","playerId":"${P8}","ref":"r8"}
expect A ack ref=r8 ok=true
expect A lot.opened data.lot.round=unsold
save A L8 data.lot.id
send O2 {"t":"bid","ref":"rb8","lotId":"${L8}","amount":0.20}
expect O2 ack ref=rb8 ok=true
expect A bid data.top.amount=0.20
save A B data.bid.id
send A {"t":"admin","op":"sold","lotId":"${L8}","bidId":"${B}","ref":"rs8"}
expect A ack ref=rs8 ok=true
expect A lot.sold data.teamId=${T2} data.counts.sold=8

log == nothing left: next auto-ends the auction
send A {"t":"admin","op":"next","ref":"end"}
expect A ack ref=end ok=true
expect A auction.ended data.auto=true
expect O1 auction.ended data.auto=true
expect V auction.ended data.auto=true
EOF
  ) -dump "$d"

  echo "== $label: final consistency"
  req GET "/auctions/$AID" "" "$TA" >/dev/null
  expect 200 .data.status completed
  local sold unsold players upcoming onblock
  sold="$(jq -r .data.counts.sold <<<"$LAST_BODY")"
  unsold="$(jq -r .data.counts.unsold <<<"$LAST_BODY")"
  players="$(jq -r .data.counts.players <<<"$LAST_BODY")"
  req GET "/auctions/$AID/players?status=upcoming" "" "$TA" >/dev/null
  upcoming="$(jq -r '.data | length' <<<"$LAST_BODY")"
  req GET "/auctions/$AID/players?status=onBlock" "" "$TA" >/dev/null
  onblock="$(jq -r '.data | length' <<<"$LAST_BODY")"
  [[ "$sold" == 8 && "$unsold" == 0 && "$upcoming" == 0 && "$((sold + unsold + upcoming))" == "$players" ]]
  check "counts sold=$sold unsold=$unsold upcoming=$upcoming sum to players=$players" $?
  [[ "$onblock" == 0 ]]; check "no player on the block ($onblock)" $?
  local open
  open="$(dbtool count lots "{\"auctionId\":{\"\$oid\":\"$AID\"},\"status\":\"open\"}" | tail -n 1)"
  [[ "$open" == 0 ]]; check "no open lot ($open)" $?
  consistent "$T1" "$label T1"
  consistent "$T2" "$label T2"
  local seqgaps
  seqgaps="$(grep -c 'seq gap' "$d" || true)"
  [[ "$seqgaps" == 0 ]]; check "no seq gap in the dump ($seqgaps)" $?
}

# usage_minutes: the primary project's minutes this month (from the admin report).
usage_minutes() {
  req GET "/auctions/$AID/live/media/usage" "" "$TA" >/dev/null
  [[ "$LAST_STATUS" == 200 ]] || { echo "FATAL: usage returned $LAST_STATUS: $LAST_BODY" >&2; exit 2; }
  jq -r '.data.projects[] | select(.name=="primary") | .minutes' <<<"$LAST_BODY"
}

echo "== baseline"
sleep 2
G0="$(goroutines_settled)"
RSS0="$(rss_mb)"
echo "   goroutines $G0, rss ${RSS0} MB"

run_auction "run 1"
sleep $((IDLE + 5)) # every socket is closed; the idle room exits
G1="$(goroutines_settled)"
RSS1="$(rss_mb)"
[[ "$G1" == "$G0" ]]; check "goroutines back to baseline after run 1 ($G1 vs $G0), rss ${RSS1} MB" $?

run_auction "run 2"
sleep $((IDLE + 5))
G2="$(goroutines_settled)"
RSS2="$(rss_mb)"
[[ "$G2" == "$G0" ]]; check "goroutines back to baseline after run 2 ($G2 vs $G0), rss ${RSS2} MB" $?
[[ "$((RSS2 - RSS1))" -lt 30 ]]; check "rss grew by $((RSS2 - RSS1)) MB between runs 1 and 2 (limit 30)" $?

if [[ "${SKIP_USAGE:-}" == 1 ]]; then
  echo "== usage: skipped"
  summary
  exit $?
fi

echo "== usage: report shape and non-admin refusal"
req GET "/auctions/$AID/live/media/usage" "" "$TO1" >/dev/null
expect 403
req GET "/auctions/$AID/live/media/usage" "" "$TA"
expect 200 .data.limit 5000
expect 200 '.data.month | test("^[0-9]{4}-[0-9]{2}$")' true
expect 200 '.data.projects | map(.name) | join(",")' primary,fallback
expect 200 '.data.projects[0] | .configured and .active and .reachable' true
expect 200 '.data.projects[1].active' false

echo "== usage: two users in a call for 125 s, then they leave"
M0="$(usage_minutes)"
SCN="$TMP/scn"; OUT="$TMP/out"
rm -f "$SCN"; mkfifo "$SCN"; : >"$OUT"
wsclient -base "$WS_BASE" < "$SCN" > "$OUT" 2>&1 &
WS_PID=$!
exec 3>"$SCN"
say() { printf '%s\n' "$@" >&3; }
stage() {
  say "log $1"
  local i
  for i in $(seq 1 3000); do grep -q "^== $1\$" "$OUT" && return 0; sleep 0.1; done
  echo "FATAL: wsclient never reached stage $1" >&2; tail -n 5 "$OUT" >&2; exit 2
}
say "conn O1 $TO1 $AID" "conn V $TV $AID"
say 'send O1 {"t":"call","on":true}' 'send V {"t":"call","on":true}'
say 'sleep 1000' 'send O1 {"t":"resync"}' 'expect O1 snapshot data.presence.inCall=2'
say 'sleep 125000' 'send O1 {"t":"resync"}' 'expect O1 snapshot data.presence.inCall=2'
stage in-call-125s
M1="$(usage_minutes)"
D=$((M1 - M0))
[[ "$D" -ge 4 && "$D" -le 5 ]]; check "after 125 s two users in a call: +$D minutes (want 4..5)" $?
say 'send O1 {"t":"call","on":false}' 'drop V'
say 'sleep 3000' 'send O1 {"t":"resync"}' 'expect O1 snapshot data.presence.inCall=0'
stage left
M2="$(usage_minutes)"
echo "   after leaving: $M2 (was $M1)"
say 'sleep 65000'
stage quiet-65s
M3="$(usage_minutes)"
[[ "$M3" == "$M2" ]]; check "no further increase over 65 s after leaving ($M2 -> $M3)" $?
exec 3>&-
wait "$WS_PID"; WS_PID=""
cat "$OUT"
ws_tally "$OUT"

summary
