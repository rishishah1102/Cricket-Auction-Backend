#!/usr/bin/env bash
# Smoke test for the realtime transport: handshake, origin, snapshot, presence,
# reactions, resync, slow consumer, idle keepalive, goroutine leaks, SIGTERM.
#
#   SERVER_LOG=/path/server.log BASE=http://localhost:8080 SERVER_PID=<server pid> \
#   LIVE_ROOM_IDLE_SECONDS=5 WS_ORIGIN=http://localhost:5173 scripts/smoke/live_room.sh
#
# The server must run with APP_ENV=development, MAIL_PROVIDER=log, the same
# LIVE_ROOM_IDLE_SECONDS and WS_ORIGIN listed in CORS_ORIGINS. SERVER_PID is the
# server process itself (a built binary, not `go run`): the last step sends it
# SIGTERM. Without SERVER_PID that step is skipped.
set -uo pipefail
cd "$(dirname "$0")"
# shellcheck source=lib.sh
source ./lib.sh
# shellcheck source=live_fixture.sh
source ./live_fixture.sh

IDLE="${LIVE_ROOM_IDLE_SECONDS:-5}"
WS_ORIGIN="${WS_ORIGIN:-http://localhost:5173}"
TMP="$(mktemp -d)"
trap 'rm -rf "$TMP" "$WSCLIENT_BIN"' EXIT

EXPIRED="$(wsclient -mint-expired "$UO1")" || { echo "FATAL: mint-expired failed" >&2; exit 2; }
export EXPIRED

echo "== handshake failures"
ws_run <(cat <<'EOF'
# H1 never authenticates; it is checked last, after its 5 s window.
dial H1
dial H2
send H2 {"t":"auth","token":"garbage"}
send H2 {"t":"join","auctionId":"${AID}"}
closed H2 4401 UNAUTHENTICATED
dial H3
send H3 {"t":"auth","token":"${EXPIRED}"}
send H3 {"t":"join","auctionId":"${AID}"}
closed H3 4401 TOKEN_EXPIRED
dial H4
send H4 {"t":"auth","token":"${TX}"}
send H4 {"t":"join","auctionId":"${AID}"}
closed H4 4404
dial H5
sendbig H5 5000
closed H5 1009
dial H6
send H6 {"t":"join","auctionId":"${AID}"}
closed H6 4400
sleep 2500
closed H1 4408
EOF
)

echo "== origin check"
ws_run <(echo "dialfail E 403") -origin https://evil.test
ws_run <(printf 'conn OK %s %s\nclose OK\n' "$TA" "$AID") -origin "$WS_ORIGIN"

echo "== snapshot, presence, reactions, resync, slow consumer, idle keepalive"
ws_run <(cat <<'EOF'
conn A ${TA} ${AID}
check A data.auction.status=draft data.lot=null data.me.role=admin data.me.canAdmin=true data.presence?
save A EPOCH epoch
conn O1 ${TO1} ${AID}
check O1 data.auction.status=draft data.lot=null data.me.role=owner data.me.teamId=${T1} data.me.canBid=true data.teams.0.maxBid=1.60 data.teams.1.maxBid=1.60
conn V ${TV} ${AID}
check V data.auction.status=draft data.lot=null data.me.role=viewer data.me.canBid=false data.me.canAdmin=false data.teams.0.maxBid=1.60
expect V presence data.owners=1 data.viewers=1 data.admins=1 data.people.0.role=admin

log V sends 5 reacts in a burst; others see exactly 1
send V {"t":"react","emoji":"🔥"}
send V {"t":"react","emoji":"🔥"}
send V {"t":"react","emoji":"🔥"}
send V {"t":"react","emoji":"🔥"}
send V {"t":"react","emoji":"🔥"}
expect A react data.emoji=🔥 data.userId=${UV}
expect O1 react data.emoji=🔥
none A react 700
none O1 react 300
log emoji outside the allow-list is ignored
send V {"t":"react","emoji":"💩"}
none A react 700

log live ops answer NOT_LIVE until Task 3
send O1 {"t":"bid","ref":"b1","lotId":"0123456789abcdef01234567","amount":0.2}
expect O1 ack ref=b1 ok=false error.code=NOT_LIVE

log a well-formed command with a bad field is acked VALIDATION_FAILED; the socket stays open
send O1 {"t":"bid","ref":"v1","lotId":"x","amount":0.205}
expect O1 ack ref=v1 ok=false error.code=VALIDATION_FAILED
send O1 {"t":"debug","ref":"v2","op":"flood","n":"x"}
expect O1 ack ref=v2 ok=false error.code=VALIDATION_FAILED
send O1 {"t":"bid","ref":"v3","lotId":"x","amount":-1}
expect O1 ack ref=v3 ok=false error.code=VALIDATION_FAILED
send O1 {"t":"resync"}
expect O1 snapshot data.me.role=owner

log a malformed envelope closes 4400 (not JSON / no "t")
conn M1 ${TV} ${AID}
send M1 this is not json
closed M1 4400
conn M2 ${TV} ${AID}
send M2 {"ref":"no-type"}
closed M2 4400

log resync keeps the epoch
send A {"t":"resync"}
expect A snapshot epoch=${EPOCH} data.auction.status=draft

log slow consumer: S stops reading, A floods
close O1
close V
conn S ${TV} ${AID} noread
send A {"t":"debug","op":"flood","n":20000,"bytes":4096}
sleep 1500
closed S 4429
expect A debug data.pad?
sleep 1000
send A {"t":"resync"}
expect A snapshot epoch=${EPOCH}

log 40 s idle: no close, resync still works
sleep 40000
send A {"t":"resync"}
expect A snapshot epoch=${EPOCH}
close A
EOF
)
grep -q 'ws slow consumer evicted' "$SERVER_LOG"; check "server log has 'ws slow consumer evicted'" $?
grep -q "$TO1\|$TA\|$TV" "$SERVER_LOG"; [[ $? -ne 0 ]]; check "server log never contains an access token" $?

echo "== goroutines: G0 + 1 + 2N with N=5, back to G0, 3 cycles"
sleep $((IDLE + 3))
G0="$(goroutines_settled)"
echo "   G0=$G0"
WANT=$((G0 + 1 + 2 * 5))
export WANT
AFTER=()
for cycle in 1 2 3; do
  ws_run <(cat <<'EOF'
conn A ${TA} ${AID}
conn A2 ${TA2} ${AID}
conn O1 ${TO1} ${AID}
conn O2 ${TO2} ${AID}
conn V ${TV} ${AID}
goroutines ${WANT}
close A
close A2
close O1
close O2
close V
EOF
)
  sleep $((IDLE + 3))
  g="$(goroutines_settled)"
  AFTER+=("$g")
  [[ "$g" == "$G0" ]]; check "cycle $cycle: goroutines back to G0 ($g == $G0)" $?
done
[[ "${AFTER[0]}" == "${AFTER[2]}" ]]; check "cycle 3 equals cycle 1 (${AFTER[2]} == ${AFTER[0]})" $?

if [[ -n "${SERVER_PID:-}" ]]; then
  echo "== SIGTERM with 3 clients connected"
  cat > "$TMP/term.scn" <<'EOF'
conn A ${TA} ${AID}
conn O1 ${TO1} ${AID}
conn V ${TV} ${AID}
sleep 9000
expect A server.restarting
closed A 1001
expect O1 server.restarting
closed O1 1001
expect V server.restarting
closed V 1001
EOF
  wsclient -base "$WS_BASE" < "$TMP/term.scn" > "$TMP/term.out" &
  WSPID=$!
  sleep 6  # room Load against Atlas takes ~2 s
  T0="$(date +%s%N)"
  kill -TERM "$SERVER_PID"
  for _ in $(seq 1 150); do kill -0 "$SERVER_PID" 2>/dev/null || break; sleep 0.1; done
  T1="$(date +%s%N)"
  wait "$WSPID"
  cat "$TMP/term.out"
  ws_tally "$TMP/term.out"
  ELAPSED=$(( (T1 - T0) / 1000000 ))
  ! kill -0 "$SERVER_PID" 2>/dev/null; check "server exited after SIGTERM (${ELAPSED} ms)" $?
  [[ "$ELAPSED" -lt 10000 ]]; check "shutdown within 10 s" $?
  grep -q 'shutdown complete' "$SERVER_LOG"; check "server log has 'shutdown complete'" $?
else
  echo "== SIGTERM step skipped (SERVER_PID not set)"
fi

summary
