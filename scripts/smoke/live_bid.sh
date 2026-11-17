#!/usr/bin/env bash
# Smoke test for live bidding: gating, tiers, purse reserve, undo, bid modes,
# same-amount races, squad/overseas edges and bid latency.
#
#   SERVER_LOG=/path/server.log BASE=http://localhost:8080 scripts/smoke/live_bid.sh
#
# The server must run with APP_ENV=development and MAIL_PROVIDER=log.
set -uo pipefail
cd "$(dirname "$0")"
# shellcheck source=lib.sh
source ./lib.sh
# shellcheck source=live_fixture.sh
source ./live_fixture.sh

TMP="$(mktemp -d)"
trap 'rm -rf "$TMP" "$WSCLIENT_BIN"' EXIT

# dumped DUMPFILE CONN TYPE PATH: PATH of the last TYPE message CONN received.
dumped() {
  jq -r --arg c "$2" --arg t "$3" "select(.conn==\$c and .msg.t==\$t) | .msg$4" "$1" | tail -n 1
}

echo "== bids before go live"
export P1 P2
ws_run <(cat <<'EOF'
conn O1 ${TO1} ${AID}
send O1 {"t":"bid","ref":"x1","lotId":"0123456789abcdef01234567","amount":0.20}
expect O1 ack ref=x1 ok=false error.code=NOT_LIVE
EOF
)

echo "== gating, tiers and the reserve"
D1="$TMP/d1.jsonl"
ws_run <(cat <<'EOF'
conn A ${TA} ${AID}
conn O1 ${TO1} ${AID}
conn O2 ${TO2} ${AID}
conn V ${TV} ${AID}
send A {"t":"admin","op":"goLive","ref":"g"}
expect A ack ref=g ok=true
send A {"t":"admin","op":"next","playerId":"${P1}","ref":"n"}
expect A ack ref=n ok=true
expect A lot.opened data.lot.nextMin=0.20
save A LOT data.lot.id
send V {"t":"bid","ref":"v1","lotId":"${LOT}","amount":0.20}
expect V ack ref=v1 ok=false error.code=FORBIDDEN
send O1 {"t":"bid","ref":"lo","lotId":"${LOT}","amount":0.15}
expect O1 ack ref=lo ok=false error.code=BID_TOO_LOW
send O1 {"t":"bid","ref":"b1","lotId":"${LOT}","amount":0.20}
expect O1 ack ref=b1 ok=true
expect A bid data.top.teamId=${T1} data.top.amount=0.20 data.nextMin=0.25 data.bid.amount=0.20 data.bid.source=owner
expect O1 bid data.top.teamId=${T1} data.nextMin=0.25
expect O2 bid data.top.teamId=${T1} data.nextMin=0.25
expect V bid data.top.teamId=${T1} data.nextMin=0.25
send O1 {"t":"bid","ref":"b2","lotId":"${LOT}","amount":0.25}
expect O1 ack ref=b2 ok=false error.code=ALREADY_TOP
send O2 {"t":"bid","ref":"st","lotId":"0123456789abcdef01234567","amount":0.25}
expect O2 ack ref=st ok=false error.code=LOT_CLOSED
send O1 {"t":"bid","ref":"ot","lotId":"${LOT}","teamId":"${T2}","amount":0.30}
expect O1 ack ref=ot ok=false error.code=FORBIDDEN
send A {"t":"bid","ref":"t1","lotId":"${LOT}","teamId":"${T2}","amount":0.95}
expect A ack ref=t1 ok=true
expect A bid data.top.teamId=${T2} data.nextMin=1.00 data.bid.source=auctioneer
send O1 {"t":"bid","ref":"t2","lotId":"${LOT}","amount":1.00}
expect O1 ack ref=t2 ok=true
expect A bid data.top.teamId=${T1} data.top.amount=1.00 data.nextMin=1.10
send O2 {"t":"bid","ref":"r1","lotId":"${LOT}","amount":1.65}
expect O2 ack ref=r1 ok=false error.code=PURSE_EXCEEDED
send O2 {"t":"bid","ref":"r2","lotId":"${LOT}","amount":1.60}
expect O2 ack ref=r2 ok=true
expect A bid data.top.teamId=${T2} data.top.amount=1.60 data.nextMin=1.70
log undo works while paused
send A {"t":"admin","op":"pause","ref":"p"}
expect A ack ref=p ok=true
send O1 {"t":"bid","ref":"pb","lotId":"${LOT}","amount":1.70}
expect O1 ack ref=pb ok=false error.code=AUCTION_PAUSED
send A {"t":"admin","op":"undo","lotId":"${LOT}","ref":"u1"}
expect A ack ref=u1 ok=true
expect A bid.undone data.top.teamId=${T1} data.top.amount=1.00 data.nextMin=1.10
send A {"t":"admin","op":"resume","ref":"rs"}
expect A ack ref=rs ok=true
send A {"t":"admin","op":"undo","lotId":"${LOT}","ref":"u2"}
expect A ack ref=u2 ok=true
expect A bid.undone data.top.teamId=${T2} data.top.amount=0.95 data.nextMin=1.00
send O1 {"t":"admin","op":"undo","lotId":"${LOT}","ref":"u3"}
expect O1 ack ref=u3 ok=false error.code=FORBIDDEN
send A {"t":"resync"}
expect A snapshot data.lot.top.teamId=${T2}
EOF
) -dump "$D1"
LOT="$(dumped "$D1" A lot.opened .data.lot.id)"
export LOT
MSG="$(jq -r 'select(.conn=="O1" and .msg.t=="ack" and .msg.ref=="lo") | .msg.error.message' "$D1")"
[[ "$MSG" == *"₹0.20 Cr"* ]]; check "BID_TOO_LOW message names ₹0.20 Cr ($MSG)" $?
SNAPN="$(dumped "$D1" A snapshot '.data.lot.bids | length')"
DBN="$(dbtool count bids "{\"lotId\":{\"\$oid\":\"$LOT\"},\"undone\":false}" | tail -n 1)"
[[ "$SNAPN" == 2 && "$DBN" == 2 ]]; check "snapshot bids ($SNAPN) match live bids in Mongo ($DBN)" $?

echo "== the room reloads from the bids; undo down to none"
sleep 7 # LIVE_ROOM_IDLE_SECONDS=5 closes the empty room
ws_run <(cat <<'EOF'
conn A ${TA} ${AID}
check A data.lot.top.teamId=${T2} data.lot.top.amount=0.95 data.lot.nextMin=1.00
send A {"t":"admin","op":"undo","lotId":"${LOT}","ref":"u4"}
expect A ack ref=u4 ok=true
expect A bid.undone data.top.teamId=${T1} data.top.amount=0.20 data.nextMin=0.25
send A {"t":"admin","op":"undo","lotId":"${LOT}","ref":"u5"}
expect A ack ref=u5 ok=true
expect A bid.undone data.top=null data.nextMin=0.20
send A {"t":"admin","op":"undo","lotId":"${LOT}","ref":"u6"}
expect A ack ref=u6 ok=false error.code=NO_BIDS
send A {"t":"admin","op":"skip","ref":"s"}
expect A ack ref=s ok=true
send A {"t":"admin","op":"undo","lotId":"${LOT}","ref":"u7"}
expect A ack ref=u7 ok=false error.code=LOT_CLOSED
EOF
)
DBN="$(dbtool count bids "{\"lotId\":{\"\$oid\":\"$LOT\"},\"undone\":false}" | tail -n 1)"
[[ "$DBN" == 0 ]]; check "no live bids left in Mongo ($DBN)" $?

echo "== bid modes"
mk_auction() { # mk_auction NAME MODE -> exports AIDM TM1 (O1 owns TM1), one player
  req POST /auctions "{\"name\":\"$1\",\"kind\":\"fantasy\",\"rules\":{\"purse\":2,\"basePrice\":0.2,\"squadMin\":3,\"squadMax\":4,\"overseasMax\":1,\"bidMode\":\"$2\"}}" "$TA" >/dev/null
  [[ "$LAST_STATUS" == 201 ]] || fixture_fail "create $1 returned $LAST_STATUS: $LAST_BODY"
  AIDM="$(jq -r .data.id <<<"$LAST_BODY")"
  local code
  code="$(jq -r .data.code <<<"$LAST_BODY")"
  req POST "/auctions/$AIDM/teams" '{"name":"Mode One"}' "$TA" >/dev/null
  TM1="$(jq -r .data.id <<<"$LAST_BODY")"
  req POST "/auctions/$AIDM/teams" '{"name":"Mode Two"}' "$TA" >/dev/null
  req POST "/auctions/$AIDM/players" '{"name":"Mode Player","role":"batter","set":"Marquee","overseas":false,"basePrice":0.2}' "$TA" >/dev/null
  [[ "$LAST_STATUS" == 201 ]] || fixture_fail "create player returned $LAST_STATUS: $LAST_BODY"
  req POST /auctions/join "{\"code\":\"$code\"}" "$TO1" >/dev/null
  local mid
  mid="$(jq -r .data.memberId <<<"$LAST_BODY")"
  req PATCH "/auctions/$AIDM/members/$mid" "{\"role\":\"owner\",\"teamId\":\"$TM1\"}" "$TA" >/dev/null
  [[ "$LAST_STATUS" == 200 ]] || fixture_fail "member update returned $LAST_STATUS: $LAST_BODY"
  export AIDM TM1
}

mk_auction "Bid Mode Auctioneer" auctioneer
ws_run <(cat <<'EOF'
conn A ${TA} ${AIDM}
conn O1 ${TO1} ${AIDM}
send A {"t":"admin","op":"goLive","ref":"g"}
expect A ack ref=g ok=true
send A {"t":"admin","op":"next","ref":"n"}
expect A ack ref=n ok=true
expect A lot.opened
save A LOT data.lot.id
send O1 {"t":"bid","ref":"o","lotId":"${LOT}","amount":0.20}
expect O1 ack ref=o ok=false error.code=FORBIDDEN
send A {"t":"bid","ref":"nt","lotId":"${LOT}","amount":0.20}
expect A ack ref=nt ok=false error.code=VALIDATION_FAILED error.fields.teamId=required
send A {"t":"bid","ref":"ok","lotId":"${LOT}","teamId":"${TM1}","amount":0.20}
expect A ack ref=ok ok=true
expect A bid data.top.teamId=${TM1} data.bid.source=auctioneer
EOF
)

mk_auction "Bid Mode Owners" owners
ws_run <(cat <<'EOF'
conn A ${TA} ${AIDM}
conn O1 ${TO1} ${AIDM}
send A {"t":"admin","op":"goLive","ref":"g"}
expect A ack ref=g ok=true
send A {"t":"admin","op":"next","ref":"n"}
expect A ack ref=n ok=true
expect A lot.opened
save A LOT data.lot.id
send A {"t":"bid","ref":"a","lotId":"${LOT}","teamId":"${TM1}","amount":0.20}
expect A ack ref=a ok=false error.code=FORBIDDEN
send O1 {"t":"bid","ref":"o","lotId":"${LOT}","amount":0.20}
expect O1 ack ref=o ok=true
expect A bid data.top.teamId=${TM1} data.bid.source=owner
EOF
)

echo "== same-amount races (5 fresh lots)"
for i in 1 2 3 4 5; do
  DR="$TMP/race$i.jsonl"
  ws_run <(cat <<'EOF'
conn A ${TA} ${AID}
conn O1 ${TO1} ${AID}
conn O2 ${TO2} ${AID}
conn V ${TV} ${AID}
send A {"t":"admin","op":"next","playerId":"${P1}","ref":"n"}
expect A ack ref=n ok=true
expect A lot.opened
save A LOT data.lot.id
race O1 {"t":"bid","ref":"r1","lotId":"${LOT}","amount":0.2} O2 {"t":"bid","ref":"r1","lotId":"${LOT}","amount":0.2}
expect V bid
none V bid 400
send A {"t":"admin","op":"undo","lotId":"${LOT}","ref":"u"}
expect A ack ref=u ok=true
send A {"t":"admin","op":"skip","ref":"s"}
expect A ack ref=s ok=true
EOF
) -dump "$DR"
  RLOT="$(dumped "$DR" A lot.opened .data.lot.id)"
  OKN="$(jq -s '[.[] | select((.conn=="O1" or .conn=="O2") and .msg.t=="ack" and .msg.ref=="r1" and .msg.ok==true)] | length' "$DR")"
  LOWN="$(jq -s '[.[] | select((.conn=="O1" or .conn=="O2") and .msg.t=="ack" and .msg.ref=="r1" and .msg.ok==false and .msg.error.code=="BID_TOO_LOW")] | length' "$DR")"
  [[ "$OKN" == 1 && "$LOWN" == 1 ]]; check "race $i: one ack ok, one BID_TOO_LOW ($OKN/$LOWN)" $?
  TOPS="$(jq -s '[.[] | select(.msg.t=="bid") | .msg.data.top.teamId] | [length, (unique | length)] | @csv' "$DR" | tr -d '"')"
  [[ "$TOPS" == "4,1" ]]; check "race $i: all 4 connections saw one bid with the same top ($TOPS)" $?
  WIN_CONN="$(jq -r 'select(.msg.t=="ack" and .msg.ref=="r1" and .msg.ok==true) | .conn' "$DR")"
  WIN_TEAM="$(dumped "$DR" V bid .data.top.teamId)"
  want="$T1"; [[ "$WIN_CONN" == O2 ]] && want="$T2"
  [[ "$WIN_TEAM" == "$want" ]]; check "race $i: the acked bidder ($WIN_CONN) holds the top" $?
  N="$(dbtool count bids "{\"lotId\":{\"\$oid\":\"$RLOT\"}}" | tail -n 1)"
  [[ "$N" == 1 ]]; check "race $i: exactly one bid stored ($N)" $?
done

echo "== squad and overseas edges"
dbtool set teams "$T1" '{"squad.count":4}' >/dev/null
ws_run <(cat <<'EOF'
conn A ${TA} ${AID}
conn O1 ${TO1} ${AID}
send A {"t":"admin","op":"next","playerId":"${P1}","ref":"n"}
expect A ack ref=n ok=true
expect A lot.opened
save A LOT data.lot.id
send O1 {"t":"bid","ref":"b","lotId":"${LOT}","amount":0.20}
expect O1 ack ref=b ok=false error.code=SQUAD_FULL
send A {"t":"admin","op":"skip","ref":"s"}
expect A ack ref=s ok=true
EOF
)
dbtool set teams "$T1" '{"squad.count":2,"squad.overseas":1}' >/dev/null
ws_run <(cat <<'EOF'
conn A ${TA} ${AID}
conn O1 ${TO1} ${AID}
send A {"t":"admin","op":"next","playerId":"${P2}","ref":"n"}
expect A ack ref=n ok=true
expect A lot.opened data.lot.player.overseas=true
save A LOT data.lot.id
send O1 {"t":"bid","ref":"b","lotId":"${LOT}","amount":0.20}
expect O1 ack ref=b ok=false error.code=OVERSEAS_LIMIT
send A {"t":"admin","op":"skip","ref":"s"}
expect A ack ref=s ok=true
send A {"t":"admin","op":"next","playerId":"${P1}","ref":"n2"}
expect A ack ref=n2 ok=true
expect A lot.opened data.lot.player.overseas=false data.teams.0.maxBid?
save A LOT data.lot.id
send O1 {"t":"bid","ref":"hi","lotId":"${LOT}","amount":2.05}
expect O1 ack ref=hi ok=false error.code=PURSE_EXCEEDED
send O1 {"t":"bid","ref":"max","lotId":"${LOT}","amount":2.00}
expect O1 ack ref=max ok=true
expect A bid data.top.amount=2.00
send A {"t":"admin","op":"undo","lotId":"${LOT}","ref":"u"}
expect A ack ref=u ok=true
send A {"t":"admin","op":"skip","ref":"s2"}
expect A ack ref=s2 ok=true
EOF
)
dbtool set teams "$T1" '{"squad.count":0,"squad.overseas":0}' >/dev/null

echo "== bid latency: 30 accepted bids"
LAT="$TMP/lat.out"
: > "$LAT"
for lot in 1 2; do
  S="$TMP/lat$lot.scn"
  {
    echo 'conn A ${TA} ${AID}'
    echo 'conn O1 ${TO1} ${AID}'
    echo 'conn O2 ${TO2} ${AID}'
    echo 'send A {"t":"admin","op":"next","playerId":"${P1}","ref":"n"}'
    echo 'expect A ack ref=n ok=true'
    echo 'expect A lot.opened'
    echo 'save A LOT data.lot.id'
    for i in $(seq 0 14); do
      amt="$(awk -v i="$i" 'BEGIN{printf "%.2f", 0.20 + 0.05 * i}')"
      who=O1; [[ $((i % 2)) == 1 ]] && who=O2
      echo "send $who {\"t\":\"bid\",\"ref\":\"L${lot}_$i\",\"lotId\":\"\${LOT}\",\"amount\":$amt}"
      echo "expect $who ack ref=L${lot}_$i ok=true"
    done
    for i in $(seq 0 14); do
      echo "send A {\"t\":\"admin\",\"op\":\"undo\",\"lotId\":\"\${LOT}\",\"ref\":\"U${lot}_$i\"}"
      echo "expect A ack ref=U${lot}_$i ok=true"
    done
    echo 'send A {"t":"admin","op":"skip","ref":"s"}'
    echo 'expect A ack ref=s ok=true'
  } > "$S"
  OUT="$TMP/lat$lot.out"
  wsclient -base "$WS_BASE" < "$S" | tee "$OUT"
  ws_tally "$OUT"
  grep -E '^   rtt .* ref=L' "$OUT" >> "$LAT"
done
N="$(wc -l < "$LAT")"
[[ "$N" == 30 ]]; check "collected 30 bid round-trips ($N)" $?
P95="$(awk '{sub(/ms$/, "", $NF); print $NF}' "$LAT" | sort -n | awk '{a[NR]=$1} END{i=int(NR*0.95); if (i < NR*0.95) i++; print a[i]}')"
MAX="$(awk '{sub(/ms$/, "", $NF); print $NF}' "$LAT" | sort -n | tail -n 1)"
echo "   client ack round-trip over $N bids: p95=${P95}ms max=${MAX}ms"
# The server logs durationMs (receive->accepted) and insertMs (the one Mongo
# write) per bid; their difference is the in-process cost. Needs LOG_LEVEL=debug.
SRV="$(grep -h 'bid accepted' "$SERVER_LOG" 2>/dev/null | tail -n 30 \
  | awk '{ if (match($0, /"durationMs": ?[0-9.]+/)) { d=substr($0, RSTART, RLENGTH); sub(/.*: ?/, "", d) }
           if (match($0, /"insertMs": ?[0-9.]+/)) { i=substr($0, RSTART, RLENGTH); sub(/.*: ?/, "", i) }
           print d, i }')"
if [[ -n "$SRV" ]]; then
  p95of() { sort -n | awk '{a[NR]=$1} END{i=int(NR*0.95); if (i < NR*0.95) i++; print a[i]}'; }
  SD="$(awk '{print $1}' <<<"$SRV" | p95of)"
  SI="$(awk '{print $2}' <<<"$SRV" | p95of)"
  SO="$(awk '{printf "%.3f\n", $1 - $2}' <<<"$SRV" | p95of)"
  echo "   server, last 30 bids: p95 receive->accepted=${SD}ms, of which Mongo insert p95=${SI}ms, in-process p95=${SO}ms"
  awk -v p="$SO" 'BEGIN{exit !(p < 5)}'; check "in-process bid cost p95 ${SO}ms < 5ms" $?
else
  echo "   no 'bid accepted' log lines (run the server with LOG_LEVEL=debug)"
fi
if [[ -n "${BID_P95_MAX_MS:-}" ]]; then
  awk -v p="$P95" -v m="$BID_P95_MAX_MS" 'BEGIN{exit !(p < m)}'; check "client bid round-trip p95 ${P95}ms < ${BID_P95_MAX_MS}ms" $?
fi

summary
