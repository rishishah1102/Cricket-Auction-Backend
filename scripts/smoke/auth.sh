#!/usr/bin/env bash
# Smoke test for users and email-OTP auth. Takes about a minute (OTP cooldown).
#   SERVER_LOG=/path/to/server.log BASE=http://localhost:8081 scripts/smoke/auth.sh
set -uo pipefail
cd "$(dirname "$0")"
# shellcheck source=lib.sh
source ./lib.sh

: "${SERVER_LOG:?set SERVER_LOG to the file the server output is teed into}"

TS="$(date +%s)"
EMAIL="rishi.test.$TS@example.com"
MESSY=" Rishi.Test.$TS@Example.COM "

echo "== OTP request: normalised email, cooldown"
prev="$(otp_lines)"
req POST /auth/otp/request "{\"email\":\"$MESSY\"}"
expect 202 .data.sent true
req POST /auth/otp/request "{\"email\":\"$EMAIL\"}"
expect 429 .error.code RATE_LIMITED
req POST /auth/otp/request '{"email":"not-an-email"}'
expect 422 .error.fields.email "must be a valid email"

echo "== wrong code 5x then locked out"
real="$(wait_code "$prev")"
wrong="000000"; [[ "$real" == "$wrong" ]] && wrong="111111"
for i in 1 2 3 4 5; do
  req POST /auth/otp/verify "{\"email\":\"$EMAIL\",\"code\":\"$wrong\"}"
  expect 422 .error.code OTP_INVALID
done
req POST /auth/otp/verify "{\"email\":\"$EMAIL\",\"code\":\"$wrong\"}"
expect 429 .error.code OTP_TOO_MANY_ATTEMPTS
req POST /auth/otp/verify "{\"email\":\"$EMAIL\",\"code\":\"$real\"}"
expect 429 .error.code OTP_TOO_MANY_ATTEMPTS

echo "== wait out the 45s cooldown, then sign up"
sleep 46
prev="$(otp_lines)"
req POST /auth/otp/request "{\"email\":\"$EMAIL\"}"
expect 202 .data.sent true
code="$(wait_code "$prev")"
req POST /auth/otp/verify "{\"email\":\"$EMAIL\",\"code\":\"$code\"}"
expect 200 .data.isNew true
expect 200 .data.user.email "$EMAIL"
[[ "$(jq -r '.data.accessToken|length>0' <<<"$LAST_BODY")" == true ]] && { echo "   ok   accessToken present"; PASSED=$((PASSED+1)); } || { echo "   FAIL accessToken"; FAILED=$((FAILED+1)); }
[[ "$(jq -r '.data.refreshToken|length>0' <<<"$LAST_BODY")" == true ]] && { echo "   ok   refreshToken present"; PASSED=$((PASSED+1)); } || { echo "   FAIL refreshToken"; FAILED=$((FAILED+1)); }
FIRST_ID="$(jq -r .data.user.id <<<"$LAST_BODY")"
req POST /auth/otp/verify "{\"email\":\"$EMAIL\",\"code\":\"$code\"}"
expect 422 .error.code OTP_INVALID

echo "== second sign-in: same user, isNew false"
login "$EMAIL"
expect 200 .data.isNew false
if [[ "$USER_ID" == "$FIRST_ID" ]]; then echo "   ok   same user id"; PASSED=$((PASSED+1)); else echo "   FAIL user id changed"; FAILED=$((FAILED+1)); fi

echo "== /me"
req GET /me
expect 401 .error.code UNAUTHENTICATED
req GET /me "" "garbage.token.value"
expect 401 .error.code UNAUTHENTICATED
req GET /me "" "$TOKEN"
expect 200 .data.email "$EMAIL"
expect 200 .data.onboarded false

echo "== PATCH /me"
req PATCH /me '{"name":"Kabir","profile":{"role":"batter"}}' "$TOKEN"
expect 200 .data.onboarded true
expect 200 .data.name Kabir
req PATCH /me '{"mobile":"98765 43210"}' "$TOKEN"
expect 200 .data.name Kabir
expect 200 .data.mobile "98765 43210"
expect 200 .data.profile.role batter
req PATCH /me '{"photoUrl":"https://evil.test/x.png"}' "$TOKEN"
expect 422 .error.code VALIDATION_FAILED
expect 422 '.error.fields|has("photoUrl")' true
req PATCH /me '{"photoUrl":"https://res.cloudinary.com/demo/image/upload/x.png"}' "$TOKEN"
expect 200 .data.photoUrl "https://res.cloudinary.com/demo/image/upload/x.png"
req PATCH /me '{"mobile":"abc"}' "$TOKEN"
expect 422 '.error.fields|has("mobile")' true
req PATCH /me '{"profile":{"role":"wizard"}}' "$TOKEN"
expect 422 '.error.fields|has("profile.role")' true
req PATCH /me '{"bogus":1}' "$TOKEN"
expect 422 .error.fields.bogus "unknown field"

echo "== refresh rotation and reuse detection"
OLD_REFRESH="$REFRESH"
req POST /auth/refresh "{\"refreshToken\":\"$OLD_REFRESH\"}"
expect 200 .data.user.email "$EMAIL"
NEW_REFRESH="$(jq -r .data.refreshToken <<<"$LAST_BODY")"
NEW_ACCESS="$(jq -r .data.accessToken <<<"$LAST_BODY")"
if [[ -n "$NEW_REFRESH" && "$NEW_REFRESH" != "$OLD_REFRESH" ]]; then echo "   ok   new refresh token"; PASSED=$((PASSED+1)); else echo "   FAIL refresh not rotated"; FAILED=$((FAILED+1)); fi
req GET /me "" "$NEW_ACCESS"
expect 200 .data.email "$EMAIL"
req POST /auth/refresh "{\"refreshToken\":\"$OLD_REFRESH\"}"
expect 401 .error.code UNAUTHENTICATED
req POST /auth/refresh "{\"refreshToken\":\"$NEW_REFRESH\"}"
expect 401 .error.code UNAUTHENTICATED

echo "== logout"
login "$EMAIL"
LOGOUT_REFRESH="${REFRESH:-}"
req POST /auth/logout "{\"refreshToken\":\"$LOGOUT_REFRESH\"}"
expect 204
req POST /auth/refresh "{\"refreshToken\":\"$LOGOUT_REFRESH\"}"
expect 401 .error.code UNAUTHENTICATED

echo "== server log hygiene"
leaks=0
while read -r c; do
  [[ -z "$c" ]] && continue
  if grep -v 'otp email' "$SERVER_LOG" | grep -q "$c"; then echo "   FAIL code $c appears outside the otp email line"; leaks=1; fi
done < <(grep 'otp email' "$SERVER_LOG" | sed -nE 's/.*code is ([0-9]{6}).*/\1/p' | sort -u)
for needle in "Bearer" "$NEW_REFRESH" "$OLD_REFRESH" "$NEW_ACCESS" "$TOKEN" "$EMAIL" "rishi.test.$TS"; do
  [[ -z "$needle" ]] && continue
  if grep -qF -- "$needle" "$SERVER_LOG"; then echo "   FAIL log contains '${needle:0:12}...'"; leaks=1; fi
done
if grep -q 'otp verified' "$SERVER_LOG" && grep -q 'otp requested' "$SERVER_LOG"; then echo "   ok   service-level logs reach the app logger"; PASSED=$((PASSED+1)); else echo "   FAIL no 'otp requested'/'otp verified' in log"; FAILED=$((FAILED+1)); fi
if grep -q 'r\*\*\*@example.com' "$SERVER_LOG"; then echo "   ok   emails are masked"; PASSED=$((PASSED+1)); else echo "   FAIL no masked email in log"; FAILED=$((FAILED+1)); fi
if [[ "$leaks" -eq 0 ]]; then echo "   ok   no codes, tokens, Bearer or raw emails in log"; PASSED=$((PASSED+1)); else FAILED=$((FAILED+1)); fi

summary
