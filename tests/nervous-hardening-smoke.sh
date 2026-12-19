#!/usr/bin/env bash
# Executed smoke test for V56a hardening: scoped visibility routing, public
# redaction, independent attestation, integrity verification, backup/restore
# and corruption recovery.
set -eu

ROOT=$(cd "$(dirname "$0")/.." && pwd)
GO=${GO:-$(command -v go || echo /opt/data/toolchain/go/bin/go)}
BIN=$(mktemp "${TMPDIR:-/tmp}/aift-nervous-hardening-XXXXXX")
WORK=$(mktemp -d "${TMPDIR:-/tmp}/aift-nervous-hardening-XXXXXX")
trap 'rm -f "$BIN"; rm -rf "$WORK"' EXIT

"$GO" build -o "$BIN" ./cmd/aift

FAIL=0
ok() { echo "ok: $1"; }
bad() { echo "FAIL: $1" >&2; FAIL=1; }

check() {
	local description=$1 expected=$2 actual=$3
	if [ "$expected" = "$actual" ]; then
		ok "$description"
	else
		bad "$description (expected [$expected], got [$actual])"
	fi
}

expect_fail_contains() {
	local description=$1 pattern=$2
	shift 2
	if "$@" >"$WORK/out" 2>&1; then
		bad "$description (command unexpectedly succeeded)"
	elif grep -q "$pattern" "$WORK/out"; then
		ok "$description"
	else
		bad "$description (missing pattern [$pattern])"
		cat "$WORK/out" >&2
	fi
}

json_expr() {
	python3 -c 'import json,sys; d=json.load(sys.stdin); print(eval(sys.argv[1]))' "$1"
}

STORE="$WORK/store"
BACKUP="$WORK/backup"
RESTORED="$WORK/restored"
KEY_A=$(printf 'a%.0s' {1..64})
KEY_V=$(printf 'b%.0s' {1..64})

"$BIN" nervous --dir "$STORE" node register --id node-alpha --key-id "$KEY_A" --capability compute=1.0.0 >/dev/null
"$BIN" nervous --dir "$STORE" node register --id verifier-a --key-id "$KEY_V" --capability verification=1.0.0 >/dev/null
"$BIN" nervous --dir "$STORE" subscribe --id worker-a --max-pending 64 --max-attempts 3 >/dev/null
"$BIN" nervous --dir "$STORE" subscribe --id public-worker --max-pending 64 --max-attempts 3 \
	--topic cortex.objective.* --visibility public >/dev/null
"$BIN" nervous --dir "$STORE" subscribe --id private-worker --max-pending 64 --max-attempts 3 \
	--visibility private >/dev/null

PUBLIC_ID=$("$BIN" nervous --dir "$STORE" publish --source node-alpha --seq 1 \
	--topic cortex.objective.submitted --kind objective.submitted \
	--contract aift.event.objective.v1 --visibility public \
	--payload '{"prompt":"PUBLIC_SECRET"}' --subject job-public | json_expr "d['id']")
PRIVATE_ID=$("$BIN" nervous --dir "$STORE" publish --source node-alpha --seq 2 \
	--topic cortex.objective.submitted --kind objective.submitted \
	--contract aift.event.objective.v1 --visibility private \
	--payload '{"prompt":"PRIVATE_SECRET"}' --subject job-private | json_expr "d['id']")
ORG_ID=$("$BIN" nervous --dir "$STORE" publish --source node-alpha --seq 3 \
	--topic cortex.objective.approved --kind objective.approved \
	--contract aift.event.objective.v1 --visibility organization \
	--payload '{"prompt":"ORGANIZATION_SECRET"}' --subject job-org | json_expr "d['id']")
check "published three visible events" "3" "$("$BIN" nervous --dir "$STORE" summary | json_expr "d['events']")"

PUBLIC_DELIVERED=$("$BIN" nervous --dir "$STORE" deliver --subscriber public-worker | json_expr "d['deliveries'][0]['event_id']")
check "public subscriber receives only public event" "$PUBLIC_ID" "$PUBLIC_DELIVERED"
PRIVATE_DELIVERED=$("$BIN" nervous --dir "$STORE" deliver --subscriber private-worker | json_expr "d['deliveries'][0]['event_id']")
check "private subscriber receives only private event" "$PRIVATE_ID" "$PRIVATE_DELIVERED"
check "unscoped subscriber receives all three" "3" "$("$BIN" nervous --dir "$STORE" deliver --subscriber worker-a --limit 10 | json_expr "len(d['deliveries'])")"

PUBLIC_OBSERVE=$("$BIN" nervous --dir "$STORE" observe --public)
for forbidden in PUBLIC_SECRET PRIVATE_SECRET ORGANIZATION_SECRET node-alpha job-public job-private "$PUBLIC_ID"; do
	if printf '%s' "$PUBLIC_OBSERVE" | grep -q "$forbidden"; then
		bad "public projection leaked [$forbidden]"
	else
		ok "public projection redacts [$forbidden]"
	fi
done
check "public projection counts one public event" "1" "$("$BIN" nervous --dir "$STORE" observe --public | json_expr "d['summary']['events']")"

DIGEST=$("$BIN" nervous --dir "$STORE" digest --id "$PUBLIC_ID" | json_expr "d['digest']")
"$BIN" nervous --dir "$STORE" attest --id att-1 --event "$PUBLIC_ID" --verifier verifier-a --key "$KEY_V" --digest "$DIGEST" >/dev/null
ok "independent verifier attested the public event"
expect_fail_contains "attestation rejects a wrong digest" "digest" \
	"$BIN" nervous --dir "$STORE" attest --id att-2 --event "$PUBLIC_ID" --verifier verifier-a --key "$KEY_V" --digest "$(printf '0%.0s' {1..64})"

EVIDENCE=$("$BIN" nervous --dir "$STORE" observe | python3 -c '
import json,sys
d=json.load(sys.stdin)
match=[o for o in d["observations"] if o["id"] == sys.argv[1]][0]
print(match["evidence"], match["attestations"])
' "$PUBLIC_ID")
check "attestation changes evidence from producer-declared to independent" "independent-attestation 1" "$EVIDENCE"

"$BIN" nervous --dir "$STORE" verify >/dev/null && ok "integrity verification passes"
RETENTION=$("$BIN" nervous --dir "$STORE" retention --max-events 2 | json_expr "d['over_max_events']")
if [ "$RETENTION" -gt 0 ]; then
	ok "retention reports events over the policy limit without deleting"
else
	bad "retention did not report over-limit events"
fi

"$BIN" nervous --dir "$STORE" backup --dest "$BACKUP" >/dev/null
"$BIN" nervous verify-backup --dir "$BACKUP" >/dev/null && ok "backup manifest verifies"
"$BIN" nervous restore --from "$BACKUP" --to "$RESTORED" >/dev/null
check "restored store has the same event count" "3" "$("$BIN" nervous --dir "$RESTORED" summary | json_expr "d['events']")"

printf 'not json\n' >> "$STORE/events.jsonl"
expect_fail_contains "integrity check detects a corrupt log" "parse" \
	"$BIN" nervous --dir "$STORE" verify
"$BIN" nervous restore --from "$BACKUP" --to "$WORK/restored-after-corruption" >/dev/null
"$BIN" nervous --dir "$WORK/restored-after-corruption" verify >/dev/null && ok "restore recovers a corrupted store"

exit "$FAIL"