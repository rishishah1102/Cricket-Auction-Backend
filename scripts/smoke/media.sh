#!/usr/bin/env bash
# Smoke test for LiveKit media: participant tokens (claims decoded and checked,
# and accepted by LiveKit), mute-all, the mics lock, failover to the fallback
# project and back, the "not configured" path and config validation. This
# script manages its own server (it restarts it with different LiveKit keys).
#
#   [SMOKE_PORT=8095] [RACE=1] scripts/smoke/media.sh
#
# Needs LIVEKIT_URL, LIVEKIT_API_KEY and LIVEKIT_API_SECRET in the repo's .env.
# Their values are read into variables for comparisons only and never printed.
# The fallback phase reuses the primary project's credentials as the _2 group,
# with the URL spelled https:// instead of wss:// so the two are told apart.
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

envval() { grep -m1 "^$1=" "$ROOT/.env" | cut -d= -f2- | tr -d '\r'; }
LK_URL="$(envval LIVEKIT_URL)"
LK_KEY="$(envval LIVEKIT_API_KEY)"
LK_SECRET="$(envval LIVEKIT_API_SECRET)"
[[ -n "$LK_URL" && -n "$LK_KEY" && -n "$LK_SECRET" ]] || { echo "FATAL: LIVEKIT_* keys missing in .env" >&2; exit 2; }
LK_HTTP="https://${LK_URL#*://}"
LK_URL2="$LK_HTTP"

if [[ "${RACE:-}" == 1 ]]; then
  (cd "$ROOT" && go build -race -o "$SERVER_BIN" ./cmd/server) || { echo "FATAL: race build failed" >&2; exit 2; }
fi
IDLE=5
NO_FALLBACK=(LIVEKIT_URL_2= LIVEKIT_API_KEY_2= LIVEKIT_API_SECRET_2=)
start() { server_start LIVE_ROOM_IDLE_SECONDS=$IDLE "$@" 3>&-; }
# start_fallback: the _2 group goes through the environment, not argv.
start_fallback() {
  export LIVEKIT_URL_2="$LK_URL2" LIVEKIT_API_KEY_2="$LK_KEY" LIVEKIT_API_SECRET_2="$LK_SECRET"
  start "$@"
  unset LIVEKIT_URL_2 LIVEKIT_API_KEY_2 LIVEKIT_API_SECRET_2
}

start "${NO_FALLBACK[@]}"
# shellcheck source=live_fixture.sh
source ./live_fixture.sh
export WS_EXPECT_MS="${WS_EXPECT_MS:-8000}"

# One wsclient per phase fed through a fifo; `stage NAME` waits until it has
# finished every line sent so far.
SCN="$TMP/scn"; OUT="$TMP/out"; DUMP="$TMP/dump.jsonl"
ws_start() {
  rm -f "$SCN"; mkfifo "$SCN"; : >"$OUT"
  wsclient -base "$WS_BASE" -dump "$DUMP" < "$SCN" > "$OUT" 2>&1 &
  WS_PID=$!
  exec 3>"$SCN"
}
ws_stop() {
  exec 3>&-
  wait "$WS_PID"; WS_PID=""
  cat "$OUT"
  ws_tally "$OUT"
}
say() { printf '%s\n' "$@" >&3; }
stage() {
  say "log $1"
  local i
  for i in $(seq 1 900); do grep -q "^== $1\$" "$OUT" && return 0; sleep 0.1; done
  echo "FATAL: wsclient never reached stage $1" >&2; tail -n 5 "$OUT" >&2; exit 2
}

# claims: the JWT payload of the token in the last response (never printed).
claims() {
  local p
  p="$(jq -r .data.token <<<"$LAST_BODY" | cut -d. -f2 | tr '_-' '/+')"
  while (( ${#p} % 4 )); do p+="="; done
  base64 -d <<<"$p" 2>/dev/null
}
# token REQ_BODY TOKEN: POST /live/media-token without echoing the reply.
token() {
  req POST "/auctions/$AID/live/media-token" "$1" "$2" >/dev/null
  echo "-> POST /live/media-token $1 [$LAST_STATUS] $(jq -c 'if .data then .data.token = "<redacted>" | .data.url = "<redacted>" else . end' <<<"$LAST_BODY" 2>/dev/null)"
}
# claim JQ WANT LABEL: asserts on the decoded claims of the last token.
claim() {
  local got
  got="$(claims | jq -c "$1")"
  [[ "$got" == "$2" ]]; check "$3: $1 == $2${got:+ (got $got)}" $?
}
# lk_accepts LABEL: LiveKit's /rtc/validate accepts the last token.
lk_accepts() {
  local t code
  t="$(jq -r .data.token <<<"$LAST_BODY")"
  code="$(curl -s -o /dev/null -w '%{http_code}' --max-time 10 "$LK_HTTP/rtc/validate?access_token=$t")"
  [[ "$code" == 200 ]]; check "$1: LiveKit /rtc/validate accepts the token ($code)" $?
}

echo "== tokens on the primary project"
# Warm up: the first LiveKit call opens a keep-alive HTTP/2 connection (one
# reader goroutine) that the baseline should include.
req POST "/auctions/$AID/live/media/mute-all" "" "$TA"
expect 200 .data.muted 0
G0="$(goroutines_settled)"
echo "   baseline goroutines: $G0"
token '' "$TV"
expect 200 .data.project primary
expect 200 .data.identity "$UV"
expect 200 .data.micsLocked false
[[ "$(jq -r .data.url <<<"$LAST_BODY")" == "$LK_URL" ]]; check "V url == LIVEKIT_URL" $?
claim .video.room "\"$AID\"" V
claim .sub "\"$UV\"" V
claim .name '"Viewer Vee"' V
[[ "$(claims | jq -r .iss)" == "$LK_KEY" ]]; check "V iss == LIVEKIT_API_KEY" $?
claim '.video.canPublishSources' '["camera","microphone"]' V
claim '.video | has("roomAdmin")' false V
claim '.video.roomJoin and .video.canSubscribe and .video.canPublish' true V
claim '[.video.canPublishData, .video.canUpdateOwnMetadata]' '[false,false]' V
claim .attributes '{"role":"member"}' V
claim '.exp - .nbf' 900 V
exp_ms="$(jq -r '.data.expiresAt | sub("\\.[0-9]+";"") | fromdate' <<<"$LAST_BODY")"
[[ "$exp_ms" == "$(claims | jq .exp)" ]]; check "V expiresAt == claims.exp" $?
lk_accepts V
token '' "$TA"
expect 200 .data.identity "$UA"
claim .video.roomAdmin true A
claim .attributes '{"role":"admin"}' A
lk_accepts A
token '' "$TO1"
expect 200 .data.project primary
claim '.video | has("roomAdmin")' false O1
token '' "$TX"
expect 404
token '{"failedProject":"other"}' "$TV"
expect 422 .error.fields.failedProject "must be one of: primary, fallback"

echo "== mute-all with nobody in the call"
ws_start
say 'conn A ${TA} ${AID}' 'check A data.media.configured=true data.media.project=primary data.media.micsLocked=false' \
  'conn V ${TV} ${AID}' 'conn O1 ${TO1} ${AID}'
stage W1
req POST "/auctions/$AID/live/media/mute-all" "" "$TA"
expect 200 .data.muted 0
say 'expect V media.muted data.count=0 data.by.userId=${UA}' 'expect O1 media.muted data.count=0'
req POST "/auctions/$AID/live/media/mute-all" "" "$TO1"
expect 403 .error.code FORBIDDEN
req POST "/auctions/$AID/live/media/mute-all" "" "$TV"
expect 403 .error.code FORBIDDEN
stage W2
n="$(jq -r 'select(.conn=="V" and .msg.t=="media.muted") | .msg.data.by.name' "$DUMP" | tail -n 1)"
[[ "$n" == "Live Admin" ]]; check "media.muted by.name ($n)" $?
say 'none V media.muted 1000'

echo "== mics lock"
req POST "/auctions/$AID/live/media/mics" '{"locked":true}' "$TA"
expect 200 .data.micsLocked true
expect 200 .data.updated 0
say 'expect A media.state data.micsLocked=true data.project=primary' 'expect V media.state data.micsLocked=true' \
  'expect O1 media.state data.micsLocked=true'
stage L1
token '' "$TV"
expect 200 .data.micsLocked true
claim '.video.canPublishSources' '["camera"]' "V locked"
token '' "$TO1"
claim '.video.canPublishSources' '["camera"]' "O1 locked"
token '' "$TA"
claim '.video.canPublishSources' '["camera","microphone"]' "A locked (admin keeps the mic)"
req POST "/auctions/$AID/live/media/mics" '{"locked":true}' "$TO1"
expect 403
req POST "/auctions/$AID/live/media/mics" '{}' "$TA"
expect 422 .error.fields.locked "is required"
req POST "/auctions/$AID/live/media/mics" '{"locked":false}' "$TA"
expect 200 .data.micsLocked false
say 'expect V media.state data.micsLocked=false' 'expect A media.state data.micsLocked=false'
stage L2
token '' "$TV"
claim '.video.canPublishSources' '["camera","microphone"]' "V unlocked"

echo "== failover without a fallback project stays on primary"
token '{"failedProject":"primary"}' "$TV"
expect 200 .data.project primary
say 'none V media.state 1500'
req POST "/auctions/$AID/live/media/project" '{"project":"fallback"}' "$TA"
expect 422 .error.fields.project "is not configured"
req POST "/auctions/$AID/live/media/project" '{"project":"primary"}' "$TO1"
expect 403
stage F0
grep -q 'livekit failover' "$SERVER_LOG"; [[ $? != 0 ]]; check "no failover logged without _2 keys" $?

echo "== clients leave; goroutines settle back to the baseline"
say 'close A' 'close V' 'close O1'
stage Z1
ws_stop
sleep $((IDLE + 3))
g="$(goroutines_settled)"
[[ "$g" == "$G0" ]]; check "goroutines back to baseline ($g == $G0)" $?

echo "== a failover report while the primary is healthy is ignored (restart with _2 keys)"
server_stop
start_fallback
grep -q '"fallback": true' "$SERVER_LOG" || grep -q '"fallback":true' "$SERVER_LOG"; check "server logs livekit fallback:true" $?
ws_start
say 'conn A ${TA} ${AID}' 'conn V ${TV} ${AID}' 'check V data.media.project=primary'
stage H1
token '{"failedProject":"primary"}' "$TV"
expect 200 .data.project primary
[[ "$(jq -r .data.url <<<"$LAST_BODY")" == "$LK_URL" ]]; check "V stays on LIVEKIT_URL (primary ping ok)" $?
token '{"failedProject":"primary"}' "$TO1"
expect 200 .data.project primary
say 'none V media.state 1500' 'close A' 'close V'
stage H2
ws_stop
grep -q 'livekit failover' "$SERVER_LOG"; [[ $? != 0 ]]; check "no failover logged while the primary is healthy" $?
grep -q 'livekit primary health check failed' "$SERVER_LOG"; [[ $? != 0 ]]; check "no failed health check logged" $?

echo "== failover to the fallback project (restart: primary secret broken, _2 keys real)"
server_stop
start_fallback LIVEKIT_API_SECRET=broken-smoke-secret
ws_start
say 'conn A ${TA} ${AID}' 'conn V ${TV} ${AID}' 'conn O1 ${TO1} ${AID}' 'check O1 data.media.project=primary'
stage P1
token '' "$TV"
expect 200 .data.project primary
token '{"failedProject":"primary"}' "$TV"
expect 200 .data.project fallback
[[ "$(jq -r .data.url <<<"$LAST_BODY")" == "$LK_URL2" ]]; check "V url == LIVEKIT_URL_2" $?
lk_accepts "V fallback"
say 'expect A media.state data.project=fallback data.micsLocked=false' 'expect V media.state data.project=fallback' \
  'expect O1 media.state data.project=fallback'
stage P2
grep -q 'livekit failover' "$SERVER_LOG"; check "server logs the livekit failover warning" $?
token '' "$TO1"
expect 200 .data.project fallback
[[ "$(jq -r .data.url <<<"$LAST_BODY")" == "$LK_URL2" ]]; check "O1 plain call stays on fallback" $?
token '{"failedProject":"primary"}' "$TA"
expect 200 .data.project fallback
token '{"failedProject":"fallback"}' "$TV"
expect 200 .data.project fallback
say 'none V media.state 1500'
stage P3
n="$(grep -c 'livekit failover' "$SERVER_LOG")"
[[ "$n" == 1 ]]; check "exactly one failover logged ($n)" $?
req GET "/auctions/$AID/live" "" "$TV"
expect 200 .data.media.project fallback
req POST "/auctions/$AID/live/media/mute-all" "" "$TA"
expect 200 .data.muted 0
req POST "/auctions/$AID/live/media/project" '{"project":"primary"}' "$TA"
expect 200 .data.project primary
say 'expect V media.state data.project=primary' 'expect O1 media.state data.project=primary'
stage P4
token '' "$TV"
expect 200 .data.project primary
[[ "$(jq -r .data.url <<<"$LAST_BODY")" == "$LK_URL" ]]; check "V back on LIVEKIT_URL" $?

echo "== concurrent failover reports switch once"
pids=()
for t in "$TV" "$TO1" "$TO2" "$TA"; do
  curl -sS -o /dev/null -X POST -H 'Content-Type: application/json' -H "Authorization: Bearer $t" \
    --data '{"failedProject":"primary"}' "$API/auctions/$AID/live/media-token" &
  pids+=($!)
done
wait "${pids[@]}"
say 'expect V media.state data.project=fallback' 'none V media.state 1500'
stage P5a
n="$(grep -c 'livekit failover' "$SERVER_LOG")"
[[ "$n" == 2 ]]; check "4 concurrent reports logged one more failover ($n == 2)" $?
token '' "$TV"
expect 200 .data.project fallback
say 'close A' 'close V' 'close O1'
stage P5
ws_stop
server_stop

echo "== LiveKit not configured: the server starts and media is unavailable"
start LIVEKIT_URL= LIVEKIT_API_KEY= LIVEKIT_API_SECRET= "${NO_FALLBACK[@]}"
token '' "$TV"
expect 503 .error.code MEDIA_UNAVAILABLE
req POST "/auctions/$AID/live/media/mute-all" "" "$TA"
expect 503 .error.code MEDIA_UNAVAILABLE
req POST "/auctions/$AID/live/media/mics" '{"locked":true}' "$TA"
expect 503 .error.code MEDIA_UNAVAILABLE
req GET "/auctions/$AID/live" "" "$TV"
expect 200 .data.media.configured false
server_stop

echo "== config validation"
server_refuses LIVEKIT_API_KEY_2=only-the-key; check "only LIVEKIT_API_KEY_2 set: startup fails" $?
grep -q 'LIVEKIT_URL_2, LIVEKIT_API_KEY_2 and LIVEKIT_API_SECRET_2 must be set together' "$SERVER_REFUSE_OUT"; check "the error names the _2 group" $?
server_refuses LIVEKIT_URL=http://example.com; check "LIVEKIT_URL with http:// refused" $?
grep -q 'LIVEKIT_URL must start with wss:// or https://' "$SERVER_REFUSE_OUT"; check "the error names LIVEKIT_URL" $?
server_refuses LIVEKIT_URL= LIVEKIT_API_KEY= LIVEKIT_API_SECRET= LIVEKIT_URL_2=wss://x.example LIVEKIT_API_KEY_2=k LIVEKIT_API_SECRET_2=s
check "_2 group without the primary refused" $?
server_refuses LIVEKIT_MONTHLY_MINUTES=0; check "LIVEKIT_MONTHLY_MINUTES=0 refused" $?
grep -qF -- "$LK_SECRET" "$SERVER_REFUSE_OUT"; [[ $? != 0 ]]; check "config errors never echo the secret" $?

echo "== the server log holds no tokens or secrets"
n="$(grep -c 'access_token' "$SERVER_LOG")"; [[ "$n" == 0 ]]; check "log: access_token count $n == 0" $?
n="$(grep -c 'eyJ' "$SERVER_LOG")"; [[ "$n" == 0 ]]; check "log: eyJ count $n == 0" $?
n="$(grep -cF -- "$LK_SECRET" "$SERVER_LOG")"; [[ "$n" == 0 ]]; check "log: API secret count $n == 0" $?

summary
