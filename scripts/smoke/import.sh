#!/usr/bin/env bash
# Smoke test for the Excel player import and template.
#   go run scripts/smoke/fixtures/make_sheets.go   (once, writes scripts/smoke/fixtures/*)
#   SERVER_LOG=/path/to/server.log BASE=http://localhost:8087 scripts/smoke/import.sh
set -uo pipefail
cd "$(dirname "$0")"
# shellcheck source=lib.sh
source ./lib.sh
FX="$PWD/fixtures"

: "${SERVER_LOG:?set SERVER_LOG to the file the server output is teed into}"
for f in messy.xlsx bad.xlsx big.xlsx x.csv; do
  [[ -f "$FX/$f" ]] || { echo "missing fixture $f; run: go run scripts/smoke/fixtures/make_sheets.go" >&2; exit 2; }
done

TS="$(date +%s)"
TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT

# upload PATH_QUERY FILE [TOKEN] [FILENAME]: multipart POST, sets LAST_STATUS / LAST_BODY.
upload() {
  local path="$1" file="$2" token="${3:-$TA}" name="${4:-}"
  local part="file=@$file"
  [[ -n "$name" ]] && part="file=@$file;filename=$name"
  local out
  out="$(curl -sS -o - -w '\n%{http_code}' -X POST "$API$path" -H "Authorization: Bearer $token" -F "$part")" \
    || { echo "FATAL: curl failed" >&2; exit 2; }
  LAST_STATUS="${out##*$'\n'}"
  LAST_BODY="${out%$'\n'*}"
  jq -e . >/dev/null 2>&1 <<<"$LAST_BODY" || { echo "FATAL: non-JSON body: $LAST_BODY" >&2; exit 2; }
  echo "-> POST $path ($file) [$LAST_STATUS] $(head -c 400 <<<"$LAST_BODY")"
}
check() { if [[ "$2" == 0 ]]; then echo "   ok   $1"; PASSED=$((PASSED+1)); else echo "   FAIL $1"; FAILED=$((FAILED+1)); fi; }

echo "== sign in A (admin), B (outsider), C (viewer)"
login "smoke.ia.$TS@example.com"; TA="$TOKEN"
login "smoke.ib.$TS@example.com"; TB="$TOKEN"
login "smoke.ic.$TS@example.com"; TC="$TOKEN"
req POST /auctions '{"name":"Import Smoke Cup","kind":"fantasy","rules":{"basePrice":0.5}}' "$TA"
expect 201 .data.status draft
AID="$(jq -r .data.id <<<"$LAST_BODY")"
CODE="$(jq -r .data.code <<<"$LAST_BODY")"
req POST /auctions/join "{\"code\":\"$CODE\"}" "$TC"
expect 200 .data.role viewer
P="/auctions/$AID/players"

echo "== template download"
curl -sS -D "$TMP/h" -o "$TMP/template.xlsx" -H "Authorization: Bearer $TA" "$API$P/import/template"
grep -qi 'content-disposition: attachment; filename="cric-auction-players.xlsx"' "$TMP/h"; check "Content-Disposition attachment" $?
grep -qi 'cache-control: private, max-age=86400' "$TMP/h"; check "Cache-Control private 1 day" $?
[[ "$(head -c 4 "$TMP/template.xlsx" | xxd -p)" == "504b0304" ]]; check "template is a zip (PK header)" $?
curl -sS -o /dev/null -w '%{http_code}\n' -H "Authorization: Bearer $TC" "$API$P/import/template" | grep -q 403; check "viewer cannot download template (403)" $?

echo "== template round trip"
upload "$P/import?dryRun=true" "$TMP/template.xlsx"
expect 200 .data.valid 2
expect 200 .data.inserted 0
expect 200 '.data.errors | length' 0
req GET "/auctions/$AID" "" "$TA"
expect 200 .data.counts.players 0
upload "$P/import?dryRun=false" "$TMP/template.xlsx"
expect 200 .data.inserted 2
expect 200 .data.valid 2
req GET "/auctions/$AID" "" "$TA"
expect 200 .data.counts.players 2
req GET "$P" "" "$TA"
expect 200 '.data | map(.number) | join(",")' "1,2"
expect 200 '.data[0].name' "Virat Kohli"
expect 200 '.data[0].basePrice' 2.00
expect 200 '.data[0].stats.runs' 8004
echo "== re-import same file: already exists"
upload "$P/import?dryRun=false" "$TMP/template.xlsx"
expect 200 .data.inserted 0
expect 200 .data.invalid 2
expect 200 '.data.errors[0].message' "already exists"
expect 200 '.data.errors[0].field' name
req GET "/auctions/$AID" "" "$TA"
expect 200 .data.counts.players 2

echo "== messy.xlsx"
upload "$P/import?dryRun=true" "$FX/messy.xlsx"
expect 200 .data.valid 4
expect 200 .data.invalid 0
upload "$P/import" "$FX/messy.xlsx"
expect 200 .data.inserted 4
req GET "$P?q=messy%20keeper" "" "$TA"
expect 200 .data[0].role keeper
expect 200 .data[0].basePrice 1.50
expect 200 .data[0].stats.runs 1206
expect 200 .data[0].overseas true
expect 200 .data[0].number 3
req GET "$P?q=default%20price" "" "$TA"
expect 200 .data[0].basePrice 0.50
req GET "/auctions/$AID" "" "$TA"
expect 200 .data.counts.players 6

echo "== bad.xlsx"
upload "$P/import?dryRun=false" "$FX/bad.xlsx"
expect 200 .data.inserted 0
expect 200 .data.valid 1
expect 200 .data.invalid 3
expect 200 '.data.errors | map("\(.row):\(.field)") | join(",")' "3:name,4:basePrice,5:role"
expect 200 '.data.errors[0].message' "duplicate in file"
req GET "/auctions/$AID" "" "$TA"
expect 200 .data.counts.players 6

echo "== rejections"
upload "$P/import" "$FX/big.xlsx"
expect 422 .error.code IMPORT_INVALID
expect 422 .error.message "Max 1000 players per file."
upload "$P/import" "$FX/x.csv"
expect 422 .error.fields.file "must be an .xlsx file"
cp "$FX/x.csv" "$TMP/fake.xlsx"
upload "$P/import" "$TMP/fake.xlsx"
expect 422 .error.fields.file "must be an .xlsx file"
upload "$P/import?dryRun=maybe" "$FX/messy.xlsx"
expect 422 .error.fields.dryRun "must be true or false"
{ printf 'PK\003\004'; head -c $((3 * 1024 * 1024)) /dev/zero; } >"$TMP/huge.xlsx"
upload "$P/import" "$TMP/huge.xlsx"
expect 413 .error.fields.file "is too large (max 2 MB)"
upload "$P/import" "$FX/messy.xlsx" "$TC"
expect 403 .error.code FORBIDDEN
upload "$P/import" "$FX/messy.xlsx" "$TB"
expect 404 .error.code NOT_FOUND
curl -sS -o /dev/null -w '%{http_code}\n' -X POST "$API$P/import" -H "Authorization: Bearer $TA" -H 'Content-Type: application/json' --data '{}' | grep -q 422
check "non-multipart body is 422" $?
req GET "/auctions/$AID" "" "$TA"
expect 200 .data.counts.players 6
req POST "$P" '{"name":"Still Works","role":"batter"}' "$TA"
expect 201 .data.number 7

echo "== local auctions: no overseas or IPL-only columns"
req POST /auctions '{"name":"Import Local Cup","kind":"local"}' "$TA"
expect 201 .data.kind local
LID=$(jq -r .data.id <<<"$LAST_BODY")
LP="/auctions/$LID/players"
curl -sS -D "$TMP/lh" -o "$TMP/local.xlsx" -H "Authorization: Bearer $TA" "$API$LP/import/template"
grep -qi 'cric-auction-players-local.xlsx' "$TMP/lh"; check "local template has its own file name" $?
unzip -p "$TMP/local.xlsx" xl/sharedStrings.xml | grep -q 'Base price'; check "local template keeps the shared columns" $?
! unzip -p "$TMP/local.xlsx" xl/sharedStrings.xml | grep -qE 'Overseas|Real team|Cricbuzz name|Country'; check "local template drops Overseas, Country, Real team, Cricbuzz name" $?
unzip -p "$TMP/template.xlsx" xl/sharedStrings.xml | grep -q 'Overseas'; check "IPL template still has Overseas" $?
upload "$LP/import?dryRun=false" "$FX/messy.xlsx"
expect 200 .data.inserted 4
req GET "$LP?limit=50" "" "$TA"
expect 200 '[.data[] | select(.overseas == true)] | length' 0
req GET "/auctions/$LID/hub" "" "$TA"
expect 200 '.data.readiness[] | select(.key == "players") | .detail' "4 players"
req GET "/auctions/$AID/hub" "" "$TA"
jq -e '.data.readiness[] | select(.key == "players") | .detail | test("overseas")' <<<"$LAST_BODY" >/dev/null; check "IPL hub still shows overseas count" $?

summary
