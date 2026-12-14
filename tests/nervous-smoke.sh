#!/usr/bin/env bash
# Executed smoke test for the Federation Nervous System CLI.
# Builds the CLI, runs an end-to-end lifecycle against disposable stores, and
# asserts the contract failures that matter: idempotency, replay rejection,
# bounded mailboxes, dead letters and Observatory sanitization.
set -eu

ROOT=$(cd "$(dirname "$0")/.." && pwd)
GO=${GO:-$(command -v go || echo /opt/data/toolchain/go/bin/go)}
BIN=$(mktemp "${TMPDIR:-/tmp}/aift-nervous-smoke-XXXXXX")
WORK=$(mktemp -d "${TMPDIR:-/tmp}/aift-nervous-smoke-XXXXXX")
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

KEY=$(printf 'a%.0s' {1..64})
MAIN="$WORK/main"
FULL="$WORK/full"
RETRY="$WORK/retry"

"$BIN" nervous --dir "$MAIN" node register --id node-alpha --key-id "$KEY" \
	--capability compute=1.0.0 --capability verify=1.0.0 >/dev/null
"$BIN" nervous --dir "$MAIN" subscribe --id worker-a --max-pending 8 --max-attempts 3 >/dev/null

"$BIN" nervous --dir "$MAIN" publish --source node-alpha --seq 1 \
	--topic cortex.objective.submitted --kind objective.submitted \
	--contract aift.event.objective.v1 --payload '{"objective":"smoke"}' >/dev/null
SECOND_ID=$("$BIN" nervous --dir "$MAIN" publish --source node-alpha --seq 2 \
	--topic cortex.objective.verified --kind objective.verified \
	--contract aift.event.objective.v1 --payload '{"verified":true}' | json_expr "d['id']")
# A retry reuses the stable event id; the broker clock differs but content does not.
"$BIN" nervous --dir "$MAIN" publish --id "$SECOND_ID" --source node-alpha --seq 2 \
	--topic cortex.objective.verified --kind objective.verified \
	--contract aift.event.objective.v1 --payload '{"verified":true}' >/dev/null
"$BIN" nervous --dir "$MAIN" publish --source node-alpha --seq 3 \
	--topic cortex.objective.submitted --kind objective.submitted \
	--contract aift.event.objective.v1 --payload '{"marker":"SECRET_PAYLOAD_MARKER"}' >/dev/null
"$BIN" nervous --dir "$MAIN" publish --source node-alpha --seq 4 \
	--topic cortex.objective.submitted --kind objective.submitted \
	--contract aift.event.objective.v1 --payload '{"queued":true}' >/dev/null
check "duplicate retry did not add an event" "4" "$("$BIN" nervous --dir "$MAIN" summary | json_expr "d['events']")"

expect_fail_contains "replayed source sequence is rejected" "sequence" \
	"$BIN" nervous --dir "$MAIN" publish --source node-alpha --seq 1 \
	--topic cortex.objective.submitted --kind objective.submitted \
	--contract aift.event.objective.v1 --payload '{}'
check "rejected replay did not add an event" "4" "$("$BIN" nervous --dir "$MAIN" summary | json_expr "d['events']")"

DELIVERED=$("$BIN" nervous --dir "$MAIN" deliver --subscriber worker-a --limit 10 | json_expr "len(d['deliveries'])")
check "worker-a receives all due deliveries" "4" "$DELIVERED"
"$BIN" nervous --dir "$MAIN" deliver --subscriber worker-a --limit 10 \
	| python3 -c 'import json,sys; [print(d["event_id"]) for d in json.load(sys.stdin)["deliveries"]]' \
	| while read -r ID; do
		"$BIN" nervous --dir "$MAIN" ack --subscriber worker-a --id "$ID" >/dev/null
	done
check "acked deliveries are not redelivered" "0" "$("$BIN" nervous --dir "$MAIN" deliver --subscriber worker-a --limit 10 | json_expr "len(d['deliveries'])")"

OBSERVE=$("$BIN" nervous --dir "$MAIN" observe)
if printf '%s' "$OBSERVE" | grep -q 'SECRET_PAYLOAD_MARKER'; then
	bad "Observatory exposed event payload"
else
	ok "Observatory withholds payload"
fi
if printf '%s' "$OBSERVE" | grep -q '"subscribers": \['; then
	bad "Observatory exposed routing metadata"
else
	ok "Observatory withholds routing metadata"
fi
printf '%s' "$OBSERVE" | grep -q '"freshness_seconds"' && ok "Observatory reports freshness" || bad "Observatory missing freshness"

# Bounded mailbox, isolated store.
"$BIN" nervous --dir "$FULL" node register --id node-gamma --key-id "$(printf 'c%.0s' {1..64})" --capability compute=1.0.0 >/dev/null
"$BIN" nervous --dir "$FULL" subscribe --id tiny --max-pending 1 --max-attempts 2 >/dev/null
"$BIN" nervous --dir "$FULL" publish --source node-gamma --seq 1 \
	--topic cortex.objective.submitted --kind objective.submitted \
	--contract aift.event.objective.v1 --payload '{}' >/dev/null
expect_fail_contains "bounded subscriber rejects overflow" "mailbox is full" \
	"$BIN" nervous --dir "$FULL" publish --source node-gamma --seq 2 \
	--topic cortex.objective.submitted --kind objective.submitted \
	--contract aift.event.objective.v1 --payload '{}'
check "overflow did not add an event" "1" "$("$BIN" nervous --dir "$FULL" summary | json_expr "d['events']")"

# Retry and dead-letter path, isolated store.
"$BIN" nervous --dir "$RETRY" node register --id node-beta --key-id "$(printf 'b%.0s' {1..64})" --capability compute=1.0.0 >/dev/null
"$BIN" nervous --dir "$RETRY" subscribe --id flaky --max-pending 8 --max-attempts 2 >/dev/null
"$BIN" nervous --dir "$RETRY" publish --source node-beta --seq 1 \
	--topic cortex.objective.submitted --kind objective.submitted \
	--contract aift.event.objective.v1 --payload '{}' >/dev/null
"$BIN" nervous --dir "$RETRY" deliver --subscriber flaky >/dev/null
FIRST=$("$BIN" nervous --dir "$RETRY" deliver --subscriber flaky | json_expr "d['deliveries'][0]['event_id']")
"$BIN" nervous --dir "$RETRY" nack --subscriber flaky --id "$FIRST" --error "worker died" >/dev/null
"$BIN" nervous --dir "$RETRY" nack --subscriber flaky --id "$FIRST" --error "still broken" >/dev/null
check "exhausted attempts dead-letter" "1" "$("$BIN" nervous --dir "$RETRY" summary | json_expr "d['dead_letters']")"
check "dead letter is not redelivered" "0" "$("$BIN" nervous --dir "$RETRY" deliver --subscriber flaky --limit 10 | json_expr "len(d['deliveries'])")"

# V56a hardening: scopes, public redaction, dead-letter capacity, verify/backup.
HARD="$WORK/hard"
"$BIN" nervous --dir "$HARD" node register --id node-alpha --key-id "$KEY" --capability compute=1.0.0 >/dev/null
"$BIN" nervous --dir "$HARD" subscribe --id public-worker --topic events.public.* --visibility public >/dev/null
"$BIN" nervous --dir "$HARD" subscribe --id private-worker --topic events.* --visibility private >/dev/null
"$BIN" nervous --dir "$HARD" publish --source node-alpha --seq 1 --topic events.public.one \
	--kind objective.submitted --contract aift.event.objective.v1 --visibility public \
	--subject PUBLIC_SUBJECT --payload '{"marker":"PUBLIC_MARKER"}' >/dev/null
"$BIN" nervous --dir "$HARD" publish --source node-alpha --seq 2 --topic events.private.one \
	--kind objective.submitted --contract aift.event.objective.v1 --visibility private \
	--subject PRIVATE_SUBJECT --payload '{"marker":"PRIVATE_MARKER"}' >/dev/null

check "scope isolation: public subscriber receives only public event" "1" \
	"$("$BIN" nervous --dir "$HARD" deliver --subscriber public-worker | json_expr "len(d['deliveries'])")"
check "scope isolation: private subscriber receives only private event" "1" \
	"$("$BIN" nervous --dir "$HARD" deliver --subscriber private-worker | json_expr "len(d['deliveries'])")"
PUB_ID=$("$BIN" nervous --dir "$HARD" deliver --subscriber public-worker | json_expr "d['deliveries'][0]['event_id']")
"$BIN" nervous --dir "$HARD" ack --subscriber public-worker --id "$PUB_ID" >/dev/null

PUBLIC_OBS=$("$BIN" nervous --dir "$HARD" observe --public)
if printf '%s' "$PUBLIC_OBS" | grep -q 'PRIVATE_SUBJECT\|PRIVATE_MARKER\|PRIVATE_PAYLOAD'; then
	bad "public projection exposed private metadata"
else
	ok "public projection withholds private metadata"
fi
if printf '%s' "$PUBLIC_OBS" | grep -q 'PUBLIC_SUBJECT'; then
	bad "public projection exposed an operator subject"
else
	ok "public projection redacts subjects"
fi
check "public summary excludes private queue" "0" \
	"$("$BIN" nervous --dir "$HARD" observe --public | json_expr "d['summary']['pending']")"
FULL_OBS=$("$BIN" nervous --dir "$HARD" observe)
if printf '%s' "$FULL_OBS" | grep -q 'PUBLIC_SUBJECT'; then
	ok "operator projection includes subject"
else
	bad "operator projection missing subject"
fi

check "integrity verify passes" "ok" \
	"$("$BIN" nervous --dir "$HARD" verify | json_expr "d['status']")"

# Dead-lettering must release mailbox capacity. Create the full mailbox after
# the earlier events so the first capacity test is not confounded by them.
"$BIN" nervous --dir "$HARD" subscribe --id tiny --max-pending 1 --max-attempts 2 >/dev/null
"$BIN" nervous --dir "$HARD" publish --source node-alpha --seq 3 --topic events.capacity.one \
	--kind objective.submitted --contract aift.event.objective.v1 --visibility private >/dev/null
"$BIN" nervous --dir "$HARD" deliver --subscriber tiny >/dev/null
TINY_ID=$("$BIN" nervous --dir "$HARD" deliver --subscriber tiny | json_expr "d['deliveries'][0]['event_id']")
"$BIN" nervous --dir "$HARD" nack --subscriber tiny --id "$TINY_ID" --error "first failure" >/dev/null
"$BIN" nervous --dir "$HARD" nack --subscriber tiny --id "$TINY_ID" --error "second failure" >/dev/null
if "$BIN" nervous --dir "$HARD" publish --source node-alpha --seq 4 --topic events.capacity.two \
	--kind objective.submitted --contract aift.event.objective.v1 --visibility private >/dev/null 2>&1; then
	ok "dead letter releases mailbox capacity"
else
	bad "dead letter did not release mailbox capacity"
fi

BACKUP="$WORK/backup"
"$BIN" nervous --dir "$HARD" backup --dest "$BACKUP" >/dev/null
if "$BIN" nervous verify-backup --dir "$BACKUP" >/dev/null 2>&1; then
	ok "backup verifies with hashes and counts"
else
	bad "backup verification failed"
fi
cp -r "$BACKUP" "$WORK/backup-bad"
printf 'x\n' >> "$WORK/backup-bad/events.jsonl"
if "$BIN" nervous verify-backup --dir "$WORK/backup-bad" >/dev/null 2>&1; then
	bad "corrupted backup verified"
else
	ok "corrupted backup rejected"
fi

exit "$FAIL"