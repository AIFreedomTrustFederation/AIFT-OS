#!/usr/bin/env bash
# Executed smoke test for V56b: CLI enrollment/revocation and the read-only
# Observatory API (operator vs public projections, bounded limits).
set -eu

ROOT=$(cd "$(dirname "$0")/.." && pwd)
GO=${GO:-$(command -v go || echo /opt/data/toolchain/go/bin/go)}
BIN=$(mktemp "${TMPDIR:-/tmp}/aift-nervous-v56b-XXXXXX")
WORK=$(mktemp -d "${TMPDIR:-/tmp}/aift-nervous-v56b-XXXXXX")
PID=""
cleanup() {
	if [ -n "${PID:-}" ]; then kill "$PID" 2>/dev/null || true; wait "$PID" 2>/dev/null || true; fi
	rm -f "$BIN"
	rm -rf "$WORK"
}
trap cleanup EXIT

"$GO" build -o "$BIN" ./cmd/aift

FAIL=0
ok() { echo "ok: $1"; }
bad() { echo "FAIL: $1" >&2; FAIL=1; }

check() {
	local description=$1 expected=$2 actual=$3
	if [ "$expected" = "$actual" ]; then ok "$description"; else bad "$description (expected [$expected], got [$actual])"; fi
}

http_status() {
	python3 -c 'import urllib.request,urllib.error,sys
try:
    print(urllib.request.urlopen(sys.argv[1], timeout=5).status)
except urllib.error.HTTPError as exc:
    print(exc.code)
except Exception:
    print(0)' "$1"
}

http_body() {
	python3 -c 'import urllib.request,sys; print(urllib.request.urlopen(sys.argv[1], timeout=5).read().decode())' "$1"
}

STORE="$WORK/store"
CA="$WORK/ca"
NODES="$WORK/nodes"
ADDR="127.0.0.1:18137"

"$BIN" nervous --dir "$STORE" node register --id node-alpha --key-id "$(printf 'a%.0s' {1..64})" --capability compute=1.0.0 >/dev/null
"$BIN" nervous --dir "$STORE" node register --id node-beta --key-id "$(printf 'b%.0s' {1..64})" --capability compute=1.0.0 >/dev/null

"$BIN" transport ca --dir "$CA" >/dev/null
"$BIN" transport enroll --ca "$CA" --node node-alpha --out "$NODES/node-alpha" >"$WORK/enroll-alpha.json"
KEY_ID=$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1]))["key_id"])' "$WORK/enroll-alpha.json")
check "enrolled certificate key id is 64 hex" "64" "${#KEY_ID}"
check "enrolled key id is lowercase hex" "yes" "$(printf '%s' "$KEY_ID" | grep -Eq '^[0-9a-f]{64}$' && echo yes || echo no)"

"$BIN" nervous publish --dir "$STORE" --source node-alpha --seq 1 \
	--topic cortex.objective.submitted --kind objective.submitted \
	--contract aift.event.objective.v1 --visibility public \
	--id evt-public --payload '{"prompt":"PUBLIC_SECRET"}' >/dev/null
"$BIN" nervous publish --dir "$STORE" --source node-alpha --seq 2 \
	--topic cortex.objective.submitted --kind objective.submitted \
	--contract aift.event.objective.v1 --visibility private \
	--id evt-private --payload '{"prompt":"PRIVATE_SECRET"}' >/dev/null

export AIFT_OBSERVER_OPERATOR_TOKEN=test-operator
"$BIN" observatory serve --dir "$STORE" --addr "$ADDR" >"$WORK/obs.log" 2>&1 &
PID=$!
READY=0
for _ in $(seq 1 50); do
	if [ "$(http_status "http://$ADDR/v1/healthz")" = "200" ]; then READY=200; break; fi
	sleep 0.1
done
if [ "$READY" != "200" ]; then cat "$WORK/obs.log" >&2; fi
check "observatory health endpoint responds" "200" "$READY"

PUBLIC_BODY=$(http_body "http://$ADDR/v1/public/observations?limit=100")
OPERATOR_BODY=$(curl -sf -H "Authorization: Bearer test-operator" "http://$ADDR/v1/observations?limit=100")
check "public projection hides private event secret" "no" "$(printf '%s' "$PUBLIC_BODY" | grep -q 'PRIVATE_SECRET' && echo yes || echo no)"
check "public projection hides private event id" "no" "$(printf '%s' "$PUBLIC_BODY" | grep -q 'evt-private' && echo yes || echo no)"
check "public projection hides operator identifiers" "no" "$(printf '%s' "$PUBLIC_BODY" | grep -q 'node-alpha' && echo yes || echo no)"
check "public projection contains the public topic" "yes" "$(printf '%s' "$PUBLIC_BODY" | grep -q 'cortex.objective.submitted' && echo yes || echo no)"
check "operator projection includes the private event id and source" "yes" "$(printf '%s' "$OPERATOR_BODY" | grep -q 'evt-private' && printf '%s' "$OPERATOR_BODY" | grep -q 'node-alpha' && echo yes || echo no)"
check "public summary counts one public event" "1" "$(python3 -c 'import json,sys; print(json.load(sys.stdin)["summary"]["events"])' <<<"$PUBLIC_BODY" 2>/dev/null || python3 -c 'import json,sys; d=json.loads(sys.argv[1]); print(d["summary"]["events"])' "$PUBLIC_BODY")"
check "bounded limit is rejected" "400" "$(curl -s -o /dev/null -w "%{http_code}" -H "Authorization: Bearer test-operator" "http://$ADDR/v1/observations?limit=201")"
check "public-only endpoint works" "200" "$(http_status "http://$ADDR/v1/public/observations?limit=1")"

kill "$PID" 2>/dev/null || true
wait "$PID" 2>/dev/null || true
PID=""

"$BIN" transport revoke --cert "$NODES/node-alpha/node-alpha.crt" --crl "$WORK/crl" >/dev/null
check "revocation file records the serial" "yes" "$(grep -q '"serials"' "$WORK/crl/revoked.json" && echo yes || echo no)"

exit "$FAIL"
