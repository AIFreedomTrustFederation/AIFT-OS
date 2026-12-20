#!/usr/bin/env bash
# V57: one store owner for transport + Observatory, operator auth, public projection.
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/.." && pwd)"
TMP="$(mktemp -d)"
BIN="$TMP/aift"
export PATH="/opt/data/toolchain/go/bin:$PATH"
export GOCACHE="${GOCACHE:-/opt/data/gocache}"
export GOPATH="${GOPATH:-/opt/data/gopath}"

cleanup() {
  if [[ -n "${SERVER_PID:-}" ]]; then kill "$SERVER_PID" 2>/dev/null || true; wait "$SERVER_PID" 2>/dev/null || true; fi
  rm -rf "$TMP"
}
trap cleanup EXIT

fail() { echo "FAIL: $*" >&2; exit 1; }
check() { if [[ "$1" != "$2" ]]; then fail "$3: got $1 want $2"; fi; echo "ok: $3"; }

echo "== building aift =="
go build -o "$BIN" ./cmd/aift

echo "== generating disposable CA and server certificate =="
openssl ecparam -name prime256v1 -genkey -noout -out "$TMP/ca.key"
openssl req -x509 -key "$TMP/ca.key" -out "$TMP/ca.crt" -days 1 -subj "/CN=aift-v57-test-ca" >/dev/null 2>&1
openssl ecparam -name prime256v1 -genkey -noout -out "$TMP/server.key"
openssl req -new -key "$TMP/server.key" -out "$TMP/server.csr" -subj "/CN=localhost" >/dev/null 2>&1
openssl x509 -req -in "$TMP/server.csr" -CA "$TMP/ca.crt" -CAkey "$TMP/ca.key" -CAcreateserial -out "$TMP/server.crt" -days 1 >/dev/null 2>&1

start_server() {
  local public_only="$1"
  local env_args=()
  if [[ "$public_only" == "no" ]]; then
    env_args=(AIFT_OBSERVER_OPERATOR_TOKEN=test-operator AIFT_OBSERVER_PUBLIC_TOKEN=test-public)
  fi
  local public_arg=()
  if [[ "$public_only" == "yes" ]]; then public_arg=(--public-only); fi
  env "${env_args[@]}" "$BIN" federation serve \
    --store "$TMP/store" --ca "$TMP" --cert "$TMP/server.crt" --key "$TMP/server.key" \
    --addr 127.0.0.1:18443 --observatory-addr 127.0.0.1:18080 \
    "${public_arg[@]}" \
    >"$TMP/server.log" 2>&1 &
  SERVER_PID=$!
  for _ in $(seq 1 100); do
    if curl -sf http://127.0.0.1:18080/v1/healthz >/dev/null 2>&1; then return 0; fi
    sleep 0.1
  done
  cat "$TMP/server.log" >&2
  fail "server did not become healthy"
}

echo "== public-only combined service =="
start_server yes
check "$(curl -s -o /dev/null -w '%{http_code}' http://127.0.0.1:18080/v1/healthz)" "200" "combined health"
check "$(curl -s -o /dev/null -w '%{http_code}' 'http://127.0.0.1:18080/v1/public/observations?limit=1')" "200" "public observations"
check "$(curl -s -o /dev/null -w '%{http_code}' http://127.0.0.1:18080/v1/observations)" "401" "operator routes require a token in public-only"

kill "$SERVER_PID" 2>/dev/null || true
wait "$SERVER_PID" 2>/dev/null || true
SERVER_PID=""

echo "== operator-authenticated combined service =="
start_server no
check "$(curl -s -o /dev/null -w '%{http_code}' http://127.0.0.1:18080/v1/observations?limit=1)" "401" "operator endpoint without token"
check "$(curl -s -o /dev/null -w '%{http_code}' -H 'Authorization: Bearer test-public' http://127.0.0.1:18080/v1/observations?limit=1)" "401" "public token cannot access operator endpoint"
check "$(curl -s -o /dev/null -w '%{http_code}' -H 'Authorization: Bearer test-operator' http://127.0.0.1:18080/v1/observations?limit=1)" "200" "operator token reaches observations"
check "$(curl -s -o /dev/null -w '%{http_code}' -H 'Authorization: Bearer test-public' 'http://127.0.0.1:18080/v1/public/observations?limit=1')" "200" "public token reaches public observations"
kill "$SERVER_PID" 2>/dev/null || true
wait "$SERVER_PID" 2>/dev/null || true
SERVER_PID=""

echo "PASS: nervous-v57 integration (9 checks)"
