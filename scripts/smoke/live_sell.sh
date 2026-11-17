#!/usr/bin/env bash
# Smoke test for closing lots: sold, unsold and undo sale. Covers the sell
# transaction, double-click / two-admin sells, sells racing an in-flight bid,
# guard aborts, and that every team's purse and squad always equal the sum of
# its sold players.
#
#   SERVER_LOG=/path/server.log BASE=http://localhost:8080 scripts/smoke/live_sell.sh
#
# The server must run with APP_ENV=development and MAIL_PROVIDER=log.
set -uo pipefail
cd "$(dirname "$0")"
# shellcheck source=lib.sh
source ./lib.sh
# shellcheck source=live_fixture.sh
source ./live_fixture.sh

TMP="$(mktemp -d)"
HOLD_PID=""
trap '[[ -n "$HOLD_PID" ]] && kill "$HOLD_PID" 2>/dev/null; rm -rf "$TMP" "$WSCLIENT_BIN" "$DBTOOL_BIN"' EXIT

# sold and undoSale are one Mongo transaction (~7 round trips); against a
# remote Atlas that can take ~3 s, so expects wait up to 8 s.
export WS_EXPECT_MS="${WS_EXPECT_MS:-8000}"

# dumped DUMPFILE CONN TYPE PATH: PATH of the last TYPE message CONN received.
dumped() {
  jq -r --arg c "$2" --arg t "$3" "select(.conn==\$c and .msg.t==\$t) | .msg$4" "$1" | tail -n 1
}

# hundredths JSON_NUMBER: crore amount as integer hundredths.
hundredths() { jq -n --argjson v "$1" '$v * 100 | round'; }

# consistent TEAM: the team's purse.spent, squad.count and squad.overseas in
# Mongo (GET /teams/:id) equal the sums over its sold players (GET /players).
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
  check "$label: team $team spent=$spent count=$count overseas=$ovs == players sum=$psum count=$pcount overseas=$povs" $?
}

# player_field PLAYER JQ: prints a field of GET /players/:id.
player_field() {
  req GET "/auctions/$AID/players/$1" "" "$TA" >/dev/null
  jq -r "$2" <<<"$LAST_BODY"
}

echo "== sell basics"
D1="$TMP/d1.jsonl"
ws_run <(cat <<'EOF'
conn A ${TA} ${AID}
conn O1 ${TO1} ${AID}
conn O2 ${TO2} ${AID}
conn V ${TV} ${AID}
send A {"t":"admin","op":"sold","lotId":"0123456789abcdef01234567","bidId":"0123456789abcdef01234567","ref":"nl"}
expect A ack ref=nl ok=false error.code=NOT_LIVE
send A {"t":"admin","op":"goLive","ref":"g"}
expect A ack ref=g ok=true
send A {"t":"admin","op":"next","playerId":"${P1}","ref":"n"}
expect A ack ref=n ok=true
expect A lot.opened
save A LOT data.lot.id
send A {"t":"admin","op":"sold","lotId":"${LOT}","bidId":"0123456789abcdef01234567","ref":"nb"}
expect A ack ref=nb ok=false error.code=NO_BIDS
send A {"t":"admin","op":"sold","lotId":"${LOT}","ref":"vb"}
expect A ack ref=vb ok=false error.code=VALIDATION_FAILED
send V {"t":"admin","op":"sold","lotId":"${LOT}","bidId":"0123456789abcdef01234567","ref":"vf"}
expect V ack ref=vf ok=false error.code=FORBIDDEN
send O1 {"t":"bid","ref":"b1","lotId":"${LOT}","amount":0.20}
expect O1 ack ref=b1 ok=true
expect A bid data.top.amount=0.20
save A B1 data.bid.id
send O2 {"t":"bid","ref":"b2","lotId":"${LOT}","amount":0.25}
expect O2 ack ref=b2 ok=true
expect A bid data.top.amount=0.25
save A B2 data.bid.id
send A {"t":"admin","op":"sold","lotId":"${LOT}","bidId":"${B1}","ref":"old"}
expect A ack ref=old ok=false error.code=CONFLICT
send A {"t":"admin","op":"sold","lotId":"0123456789abcdef01234567","bidId":"${B2}","ref":"wl"}
expect A ack ref=wl ok=false error.code=LOT_CLOSED
send A {"t":"admin","op":"sold","lotId":"${LOT}","bidId":"${B2}","ref":"s"}
expect A ack ref=s ok=true
expect A lot.sold data.lotId=${LOT} data.playerId=${P1} data.teamId=${T2} data.price=0.25 data.team.id=${T2} data.team.purse.left=1.75 data.team.purse.spent=0.25 data.team.squad.count=1 data.team.maxBid=1.55 data.counts.sold=1
expect V lot.sold data.price=0.25 data.team.purse.left=1.75
expect O1 lot.sold data.teamId=${T2}
send O1 {"t":"bid","ref":"late","lotId":"${LOT}","amount":0.30}
expect O1 ack ref=late ok=false error.code=LOT_CLOSED
send A {"t":"admin","op":"unsold","lotId":"${LOT}","ref":"us"}
expect A ack ref=us ok=false error.code=LOT_CLOSED
send A {"t":"resync"}
expect A snapshot data.lot=null data.lastClosed.lotId=${LOT} data.lastClosed.status=sold data.lastClosed.price=0.25 data.lastClosed.teamId=${T2}
log the next lot's maxBid reflects the new purse (1.75 - 0.20 x (3 - 1 - 1) = 1.55)
send A {"t":"admin","op":"next","playerId":"${P3}","ref":"n2"}
expect A ack ref=n2 ok=true
expect A lot.opened
save A LOT2 data.lot.id
send O2 {"t":"bid","ref":"mx","lotId":"${LOT2}","amount":1.60}
expect O2 ack ref=mx ok=false error.code=PURSE_EXCEEDED
send O2 {"t":"bid","ref":"mx2","lotId":"${LOT2}","amount":1.55}
expect O2 ack ref=mx2 ok=true
send A {"t":"admin","op":"undo","lotId":"${LOT2}","ref":"u"}
expect A ack ref=u ok=true
send A {"t":"admin","op":"skip","ref":"sk"}
expect A ack ref=sk ok=true
EOF
) -dump "$D1"
LOT1="$(jq -r 'select(.conn=="A" and .msg.t=="lot.sold") | .msg.data.lotId' "$D1")"
DUP="$(jq -r 'select(.conn=="A" and .msg.t=="ack" and .msg.ref=="s") | .msg.dup // false' "$D1")"
[[ "$DUP" == false ]]; check "first sold ack has no dup ($DUP)" $?
T2MAX="$(jq -r --arg t "$T2" 'select(.conn=="A" and .msg.t=="lot.opened") | .msg.data.teams[] | select(.id==$t) | .maxBid' "$D1" | tail -n 1)"
[[ "$T2MAX" == 1.55 ]]; check "next lot.opened shows T2 maxBid 1.55 ($T2MAX)" $?
[[ "$(player_field "$P1" .data.status)" == sold ]]; check "P1 status sold" $?
[[ "$(player_field "$P1" .data.sale.price)" == 0.25 ]]; check "P1 sale.price 0.25" $?
[[ "$(player_field "$P1" .data.sale.teamId)" == "$T2" ]]; check "P1 sale.teamId T2" $?
req GET "/auctions/$AID" "" "$TA" >/dev/null
expect 200 .data.counts.sold 1
expect 200 '.data.liveState.lotId' null
N="$(dbtool count lots "{\"_id\":{\"\$oid\":\"$LOT1\"},\"status\":\"sold\",\"top.amount\":25,\"top.teamId\":{\"\$oid\":\"$T2\"},\"closedAt\":{\"\$exists\":true}}" | tail -n 1)"
[[ "$N" == 1 ]]; check "lot stored sold with its final top and closedAt ($N)" $?
consistent "$T1" "after sale 1"
consistent "$T2" "after sale 1"

echo "== double-click: two admins sell the same bid at once"
DD="$TMP/dd.jsonl"
ws_run <(cat <<'EOF'
conn A ${TA} ${AID}
conn A2 ${TA2} ${AID}
conn O1 ${TO1} ${AID}
conn O2 ${TO2} ${AID}
send A {"t":"admin","op":"next","playerId":"${P4}","ref":"n"}
expect A ack ref=n ok=true
expect A lot.opened
save A LOT data.lot.id
send O1 {"t":"bid","ref":"b","lotId":"${LOT}","amount":0.20}
expect O1 ack ref=b ok=true
expect A bid
save A B data.bid.id
expect A2 bid
race A {"t":"admin","op":"sold","lotId":"${LOT}","bidId":"${B}","ref":"s2"} A2 {"t":"admin","op":"sold","lotId":"${LOT}","bidId":"${B}","ref":"s3"}
expect A ack ok=true
expect A2 ack ok=true
expect A lot.sold data.price=0.20 data.teamId=${T1}
expect A2 lot.sold data.price=0.20
expect O1 lot.sold data.price=0.20
expect O2 lot.sold data.price=0.20
none A lot.sold 800
none A2 lot.sold 10
none O1 lot.sold 10
none O2 lot.sold 10
send A {"t":"admin","op":"sold","lotId":"${LOT}","bidId":"${B}","ref":"s4"}
expect A ack ref=s4 ok=true dup=true
none A lot.sold 400
EOF
) -dump "$DD"
NODUP="$(jq -s '[.[] | select(.msg.t=="ack" and (.msg.ref=="s2" or .msg.ref=="s3") and .msg.ok==true and (.msg.dup // false)==false)] | length' "$DD")"
DUPN="$(jq -s '[.[] | select(.msg.t=="ack" and (.msg.ref=="s2" or .msg.ref=="s3") and .msg.ok==true and .msg.dup==true)] | length' "$DD")"
[[ "$NODUP" == 1 && "$DUPN" == 1 ]]; check "double-click: one ack without dup, one with dup:true ($NODUP/$DUPN)" $?
for c in A A2 O1 O2; do
  n="$(jq -s --arg c "$c" '[.[] | select(.conn==$c and .msg.t=="lot.sold")] | length' "$DD")"
  [[ "$n" == 1 ]]; check "double-click: $c got exactly one lot.sold ($n)" $?
done
req GET "/auctions/$AID" "" "$TA" >/dev/null
expect 200 .data.counts.sold 2
req GET "/auctions/$AID/teams/$T1" "" "$TA" >/dev/null
expect 200 .data.purse.spent 0.20
expect 200 .data.squad.count 1
consistent "$T1" "after double-click"

echo "== a repeat sold after a room reload is still a duplicate"
DLOT="$(dumped "$DD" A lot.opened .data.lot.id)"
DB="$(dumped "$DD" A bid .data.bid.id)"
export DLOT DB
sleep 7 # LIVE_ROOM_IDLE_SECONDS=5 closes the empty room
ws_run <(cat <<'EOF'
conn A ${TA} ${AID}
check A data.lot=null data.lastClosed.lotId=${DLOT} data.lastClosed.status=sold data.lastClosed.teamId=${T1} data.lastClosed.price=0.20 data.lastClosed.playerName?
send A {"t":"admin","op":"sold","lotId":"${DLOT}","bidId":"${DB}","ref":"s"}
expect A ack ref=s ok=true dup=true
none A lot.sold 400
EOF
)
req GET "/auctions/$AID" "" "$TA" >/dev/null
expect 200 .data.counts.sold 2

echo "== sell during an in-flight bid (3 iterations)"
INF_PLAYERS=("$P6" "$P7" "$P8")
for i in 1 2 3; do
  DR="$TMP/inflight$i.jsonl"
  export IP="${INF_PLAYERS[$((i - 1))]}"
  ws_run <(cat <<'EOF'
conn A ${TA} ${AID}
conn O1 ${TO1} ${AID}
conn O2 ${TO2} ${AID}
conn V ${TV} ${AID}
send A {"t":"admin","op":"next","playerId":"${IP}","ref":"n"}
expect A ack ref=n ok=true
expect A lot.opened
save A LOT data.lot.id
send O2 {"t":"bid","ref":"b","lotId":"${LOT}","amount":0.20}
expect O2 ack ref=b ok=true
expect A bid
save A B data.bid.id
race A {"t":"admin","op":"sold","lotId":"${LOT}","bidId":"${B}","ref":"s"} O1 {"t":"bid","lotId":"${LOT}","amount":0.25,"ref":"late"}
expect A ack ref=s
expect O1 ack ref=late
sleep 300
EOF
) -dump "$DR"
  LOTI="$(dumped "$DR" A lot.opened .data.lot.id)"
  SOK="$(jq -r 'select(.conn=="A" and .msg.t=="ack" and .msg.ref=="s") | if .msg.ok then "ok" else .msg.error.code end' "$DR")"
  BOK="$(jq -r 'select(.conn=="O1" and .msg.t=="ack" and .msg.ref=="late") | if .msg.ok then "ok" else .msg.error.code end' "$DR")"
  echo "   iteration $i: sold=$SOK late bid=$BOK"
  if [[ "$SOK" == ok ]]; then
    [[ "$BOK" == LOT_CLOSED ]]; check "iteration $i: sale first, late bid LOT_CLOSED ($BOK)" $?
    PRICE="$(dumped "$DR" V lot.sold .data.price)"
    [[ "$PRICE" == 0.20 || "$PRICE" == 0.2 ]]; check "iteration $i: sold at the seen price 0.20 ($PRICE)" $?
  else
    [[ "$SOK" == CONFLICT && "$BOK" == ok ]]; check "iteration $i: bid first, sold CONFLICT ($SOK/$BOK)" $?
    NB="$(dumped "$DR" V bid .data.bid.id)"
    export LOT="$LOTI" NB
    ws_run <(cat <<'EOF'
conn A ${TA} ${AID}
send A {"t":"admin","op":"sold","lotId":"${LOT}","bidId":"${NB}","ref":"s2"}
expect A ack ref=s2 ok=true
expect A lot.sold data.price=0.25 data.teamId=${T1}
EOF
)
  fi
  [[ "$(player_field "$IP" .data.status)" == sold ]]; check "iteration $i: player sold" $?
  consistent "$T1" "iteration $i"
  consistent "$T2" "iteration $i"
done

echo "== release every sale over REST (purse back to 2.00)"
for pl in "$P1" "$P4" "$P6" "$P7" "$P8"; do
  req POST "/auctions/$AID/players/$pl/release" "" "$TA" >/dev/null
  expect 200 .data.status upcoming
done
for t in "$T1" "$T2"; do
  req GET "/auctions/$AID/teams/$t" "" "$TA" >/dev/null
  expect 200 .data.purse.left 2.00
  expect 200 .data.squad.count 0
done
req GET "/auctions/$AID" "" "$TA" >/dev/null
expect 200 .data.counts.sold 0

echo "== unsold"
DU="$TMP/du.jsonl"
ws_run <(cat <<'EOF'
conn A ${TA} ${AID}
conn V ${TV} ${AID}
conn O1 ${TO1} ${AID}
send A {"t":"admin","op":"next","playerId":"${P3}","ref":"n"}
expect A ack ref=n ok=true
expect A lot.opened
save A LOT data.lot.id
send O1 {"t":"bid","ref":"b","lotId":"${LOT}","amount":0.20}
expect O1 ack ref=b ok=true
send A {"t":"admin","op":"unsold","lotId":"${LOT}","ref":"u1"}
expect A ack ref=u1 ok=false error.code=CONFLICT
send A {"t":"admin","op":"undo","lotId":"${LOT}","ref":"ud"}
expect A ack ref=ud ok=true
send A {"t":"admin","op":"unsold","lotId":"${LOT}","ref":"u2"}
expect A ack ref=u2 ok=true
expect V lot.unsold data.lotId=${LOT} data.playerId=${P3} data.counts.unsold=1
send A {"t":"admin","op":"unsold","lotId":"${LOT}","ref":"u3"}
expect A ack ref=u3 ok=true dup=true
none V lot.unsold 400
send A {"t":"admin","op":"sold","lotId":"${LOT}","bidId":"0123456789abcdef01234567","ref":"s"}
expect A ack ref=s ok=false error.code=LOT_CLOSED
EOF
) -dump "$DU"
ULOT="$(dumped "$DU" A lot.opened .data.lot.id)"
[[ "$(player_field "$P3" .data.status)" == unsold ]]; check "P3 status unsold" $?
req GET "/auctions/$AID" "" "$TA" >/dev/null
expect 200 .data.counts.unsold 1
N="$(dbtool count lots "{\"_id\":{\"\$oid\":\"$ULOT\"},\"status\":\"unsold\",\"top\":{\"\$exists\":false}}" | tail -n 1)"
[[ "$N" == 1 ]]; check "unsold lot stored without a top ($N)" $?

echo "== undo sale"
export LOT1 ULOT
DS="$TMP/ds.jsonl"
ws_run <(cat <<'EOF'
conn A ${TA} ${AID}
conn A2 ${TA2} ${AID}
conn O1 ${TO1} ${AID}
conn O2 ${TO2} ${AID}
conn V ${TV} ${AID}
log the last lot went unsold: an older sale cannot be undone here
send A {"t":"admin","op":"undoSale","lotId":"${LOT1}","ref":"old"}
expect A ack ref=old ok=false error.code=CONFLICT
send A {"t":"admin","op":"undoSale","lotId":"${ULOT}","ref":"uns"}
expect A ack ref=uns ok=false error.code=CONFLICT
send A {"t":"admin","op":"next","playerId":"${P2}","ref":"n"}
expect A ack ref=n ok=true
expect A lot.opened
save A LOT data.lot.id
send A {"t":"admin","op":"undoSale","lotId":"${LOT1}","ref":"lo"}
expect A ack ref=lo ok=false error.code=LOT_OPEN
send O1 {"t":"bid","ref":"b1","lotId":"${LOT}","amount":0.20}
expect O1 ack ref=b1 ok=true
send O2 {"t":"bid","ref":"b2","lotId":"${LOT}","amount":0.25}
expect O2 ack ref=b2 ok=true
expect A bid data.top.amount=0.20
expect A bid data.top.amount=0.25
save A B data.bid.id
log sold and undoSale work while paused
send A {"t":"admin","op":"pause","ref":"p"}
expect A ack ref=p ok=true
send A {"t":"admin","op":"sold","lotId":"${LOT}","bidId":"${B}","ref":"s"}
expect A ack ref=s ok=true
expect V lot.sold data.price=0.25 data.teamId=${T2} data.team.purse.left=1.75 data.team.squad.count=1 data.team.squad.overseas=1 data.counts.sold=1
send A2 {"t":"admin","op":"undoSale","lotId":"${LOT}","ref":"us"}
expect A2 ack ref=us ok=true
expect V sale.undone data.lot.id=${LOT} data.lot.status=open data.lot.top.amount=0.25 data.lot.top.teamId=${T2} data.lot.top.bidId=${B} data.lot.nextMin=0.30 data.team.id=${T2} data.team.purse.left=2.00 data.team.squad.count=0 data.team.squad.overseas=0 data.team.maxBid=1.60 data.counts.sold=0
send A {"t":"admin","op":"undoSale","lotId":"${LOT}","ref":"us2"}
expect A ack ref=us2 ok=true dup=true
none V sale.undone 400
send A {"t":"resync"}
expect A snapshot data.lot.id=${LOT} data.lot.top.amount=0.25 data.lot.player.id=${P2} data.lastClosed=null data.auction.counts.sold=0
send A {"t":"admin","op":"resume","ref":"r"}
expect A ack ref=r ok=true
log bidding continues on the reopened lot
send O1 {"t":"bid","ref":"b3","lotId":"${LOT}","amount":0.30}
expect O1 ack ref=b3 ok=true
expect A bid data.top.amount=0.30 data.top.teamId=${T1}
save A B3 data.bid.id
log the room's copy of T2 got the refund: maxBid 1.60 and overseas 0 again (stale would be 1.55 / OVERSEAS_LIMIT)
send O2 {"t":"bid","ref":"b4","lotId":"${LOT}","amount":1.60}
expect O2 ack ref=b4 ok=true
expect A bid data.top.amount=1.60 data.top.teamId=${T2}
send A {"t":"admin","op":"undo","lotId":"${LOT}","ref":"u4"}
expect A ack ref=u4 ok=true
expect A bid.undone data.top.amount=0.30 data.top.bidId=${B3}
send A {"t":"admin","op":"sold","lotId":"${LOT}","bidId":"${B}","ref":"stale"}
expect A ack ref=stale ok=false error.code=CONFLICT
send A {"t":"admin","op":"sold","lotId":"${LOT}","bidId":"${B3}","ref":"s2"}
expect A ack ref=s2 ok=true
expect V lot.sold data.price=0.30 data.teamId=${T1} data.team.purse.left=1.70 data.team.squad.overseas=1 data.counts.sold=1
EOF
) -dump "$DS"
SLOT="$(dumped "$DS" A lot.opened .data.lot.id)"
[[ "$(player_field "$P2" .data.status)" == sold ]]; check "P2 sold again" $?
[[ "$(player_field "$P2" .data.sale.price)" == 0.3 || "$(player_field "$P2" .data.sale.price)" == 0.30 ]]; check "P2 sale.price 0.30" $?
req GET "/auctions/$AID/teams/$T2" "" "$TA" >/dev/null
expect 200 .data.purse.left 2.00
consistent "$T1" "after undo sale + resell"
consistent "$T2" "after undo sale + resell"
N="$(dbtool count lots "{\"_id\":{\"\$oid\":\"$SLOT\"},\"status\":\"sold\",\"top.amount\":30}" | tail -n 1)"
[[ "$N" == 1 ]]; check "resold lot stored with top 0.30 ($N)" $?

echo "== activity"
sleep 3 # entries are flushed on the room's 2 s tick
req GET "/auctions/$AID/hub" "" "$TA" >/dev/null
expect 200 '[.data.activity[] | select(.type=="lot.sold" and .data.name=="Live Player 2" and .data.team=="Thunder XI" and .data.price=="0.30")] | length' 1
expect 200 '[.data.activity[] | select(.type=="lot.sale_undone" and .data.name=="Live Player 2" and .data.team=="Royal Strikers" and .data.price=="0.25")] | length' 1
expect 200 '[.data.activity[] | select(.type=="lot.unsold" and .data.name=="Live Player 3")] | length' 1
expect 200 '[.data.activity[] | select(.type=="lot.sold" and .data.price=="0.25" and .data.team=="Royal Strikers" and .data.number > 0 and .actorName=="Live Admin")] | length' 1
expect 200 '[.data.activity[] | select(.type=="lot.sale_undone" and .actorName=="Live Admin Two")] | length' 1

echo "== guard abort: the sale is all or nothing"
req GET "/auctions/$AID/teams/$T2" "" "$TA" >/dev/null
T2SPENT="$(hundredths "$(jq -r .data.purse.spent <<<"$LAST_BODY")")"
DG="$TMP/dg.jsonl"
ws_run <(cat <<'EOF'
conn A ${TA} ${AID}
conn O1 ${TO1} ${AID}
conn O2 ${TO2} ${AID}
send A {"t":"admin","op":"next","playerId":"${P1}","ref":"n"}
expect A ack ref=n ok=true
expect A lot.opened
save A LOT data.lot.id
send O1 {"t":"bid","ref":"b1","lotId":"${LOT}","amount":0.20}
expect O1 ack ref=b1 ok=true
send O2 {"t":"bid","ref":"b2","lotId":"${LOT}","amount":0.25}
expect O2 ack ref=b2 ok=true
expect A bid data.top.amount=0.20
expect A bid data.top.amount=0.25
save A B data.bid.id
EOF
) -dump "$DG"
GLOT="$(dumped "$DG" A lot.opened .data.lot.id)"
GB="$(dumped "$DG" A bid .data.bid.id)"
dbtool set teams "$T2" '{"purse.spent":{"$numberLong":"190"}}' >/dev/null
export GLOT GB
ws_run <(cat <<'EOF'
conn A ${TA} ${AID}
check A data.lot.id=${GLOT} data.lot.top.bidId=${GB}
send A {"t":"admin","op":"sold","lotId":"${GLOT}","bidId":"${GB}","ref":"s"}
expect A ack ref=s ok=false error.code=PURSE_EXCEEDED
none A lot.sold 400
send A {"t":"resync"}
expect A snapshot data.lot.id=${GLOT} data.lot.status=open data.lot.top.amount=0.25 data.lastClosed=null
EOF
)
[[ "$(player_field "$P1" .data.status)" == onBlock ]]; check "P1 still onBlock after the aborted sale" $?
N="$(dbtool count lots "{\"_id\":{\"\$oid\":\"$GLOT\"},\"status\":\"open\",\"closedAt\":{\"\$exists\":false}}" | tail -n 1)"
[[ "$N" == 1 ]]; check "lot still open in Mongo ($N)" $?
req GET "/auctions/$AID" "" "$TA" >/dev/null
expect 200 .data.counts.sold 1
expect 200 '.data.liveState.lotId' "$GLOT"
req GET "/auctions/$AID/teams/$T2" "" "$TA" >/dev/null
expect 200 .data.purse.spent 1.90
expect 200 .data.squad.count 0
dbtool set teams "$T2" "{\"purse.spent\":{\"\$numberLong\":\"$T2SPENT\"}}" >/dev/null
ws_run <(cat <<'EOF'
conn A ${TA} ${AID}
send A {"t":"admin","op":"sold","lotId":"${GLOT}","bidId":"${GB}","ref":"s"}
expect A ack ref=s ok=true
expect A lot.sold data.price=0.25 data.teamId=${T2}
EOF
)
consistent "$T1" "after the retried sale"
consistent "$T2" "after the retried sale"

echo "== undoSale after a REST release of that player refunds nothing twice"
req POST "/auctions/$AID/players/$P1/release" "" "$TA" >/dev/null
expect 200 .data.status upcoming
ws_run <(cat <<'EOF'
conn A ${TA} ${AID}
send A {"t":"admin","op":"undoSale","lotId":"${GLOT}","ref":"u"}
expect A ack ref=u ok=false error.code=CONFLICT
none A sale.undone 400
EOF
)
[[ "$(player_field "$P1" .data.status)" == upcoming ]]; check "P1 stays upcoming" $?
N="$(dbtool count lots "{\"_id\":{\"\$oid\":\"$GLOT\"},\"status\":\"sold\"}" | tail -n 1)"
[[ "$N" == 1 ]]; check "the released lot stays sold in history ($N)" $?
req GET "/auctions/$AID/teams/$T2" "" "$TA" >/dev/null
expect 200 .data.purse.left 2.00
consistent "$T1" "after release"
consistent "$T2" "after release"

echo "== room behind Mongo: the op reloads and answers as if it had landed"
# Simulates an earlier sold / undoSale that committed with an unknown result
# while the reload after it failed: dbtool applies the op's whole effect while
# the room stays up (V holds it open) and still believes the old state. The
# next sold / undoSale must reload, emit the normal event and ack ok, and a
# repeat must then ack dup:true.
"$WSCLIENT_BIN" -base "$WS_BASE" < <(printf 'conn V %s %s\nsleep 120000\n' "$TV" "$AID") >/dev/null 2>&1 &
HOLD_PID=$!
sleep 3
DV="$TMP/dv.jsonl"
ws_run <(cat <<'EOF'
conn A ${TA} ${AID}
conn O2 ${TO2} ${AID}
send A {"t":"admin","op":"next","playerId":"${P5}","ref":"n"}
expect A ack ref=n ok=true
expect A lot.opened
save A LOT data.lot.id
send O2 {"t":"bid","ref":"b","lotId":"${LOT}","amount":0.20}
expect O2 ack ref=b ok=true
expect A bid data.top.amount=0.20
EOF
) -dump "$DV"
VLOT="$(dumped "$DV" A lot.opened .data.lot.id)"
VB="$(dumped "$DV" A bid .data.bid.id)"
export VLOT VB
NOW='{"$date":"2026-11-17T00:00:00Z"}'
dbtool set lots "$VLOT" "{\"status\":\"sold\",\"closedAt\":$NOW,\"top\":{\"teamId\":{\"\$oid\":\"$T2\"},\"bidId\":{\"\$oid\":\"$VB\"},\"amount\":{\"\$numberLong\":\"20\"}}}" >/dev/null
dbtool set players "$P5" "{\"status\":\"sold\",\"sale\":{\"teamId\":{\"\$oid\":\"$T2\"},\"lotId\":{\"\$oid\":\"$VLOT\"},\"price\":{\"\$numberLong\":\"20\"},\"soldAt\":$NOW}}" >/dev/null
dbtool inc teams "$T2" '{"purse.spent":{"$numberLong":"20"},"squad.count":1,"squad.bat":1,"squad.overseas":1}' >/dev/null
dbtool inc auctions "$AID" '{"counts.sold":1}' >/dev/null
dbtool set auctions "$AID" '{"liveState.lotId":null}' >/dev/null
ws_run <(cat <<'EOF'
conn A ${TA} ${AID}
check A data.lot.id=${VLOT} data.lot.status=open
send A {"t":"admin","op":"sold","lotId":"${VLOT}","bidId":"${VB}","ref":"s"}
expect A ack ref=s ok=true
expect A lot.sold data.lotId=${VLOT} data.price=0.20 data.teamId=${T2} data.team.purse.left=1.80 data.team.squad.overseas=1
send A {"t":"admin","op":"sold","lotId":"${VLOT}","bidId":"${VB}","ref":"s2"}
expect A ack ref=s2 ok=true dup=true
none A lot.sold 400
send A {"t":"resync"}
expect A snapshot data.lot=null data.lastClosed.lotId=${VLOT} data.lastClosed.status=sold
EOF
)
consistent "$T2" "after the diverged sold"

dbtool set lots "$VLOT" '{"status":"open"}' >/dev/null
dbtool set players "$P5" '{"status":"onBlock"}' >/dev/null
dbtool inc teams "$T2" '{"purse.spent":{"$numberLong":"-20"},"squad.count":-1,"squad.bat":-1,"squad.overseas":-1}' >/dev/null
dbtool inc auctions "$AID" '{"counts.sold":-1}' >/dev/null
dbtool set auctions "$AID" "{\"liveState.lotId\":{\"\$oid\":\"$VLOT\"}}" >/dev/null
ws_run <(cat <<'EOF'
conn A ${TA} ${AID}
check A data.lot=null data.lastClosed.lotId=${VLOT}
send A {"t":"admin","op":"undoSale","lotId":"${VLOT}","ref":"u"}
expect A ack ref=u ok=true
expect A sale.undone data.lot.id=${VLOT} data.lot.status=open data.lot.top.bidId=${VB} data.team.id=${T2} data.team.purse.left=2.00 data.team.squad.count=0
send A {"t":"admin","op":"undoSale","lotId":"${VLOT}","ref":"u2"}
expect A ack ref=u2 ok=true dup=true
none A sale.undone 400
send A {"t":"admin","op":"sold","lotId":"${VLOT}","bidId":"${VB}","ref":"s3"}
expect A ack ref=s3 ok=true
expect A lot.sold data.price=0.20 data.teamId=${T2} data.team.purse.left=1.80
EOF
)
kill "$HOLD_PID" 2>/dev/null; HOLD_PID=""
consistent "$T1" "final"
consistent "$T2" "final"

summary
