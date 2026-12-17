#!/usr/bin/env bash
# no-harness: protected publication gate performs a gated git push and records signed evidence; it is intentionally a wrapper, not a mutating build script.
# Protected candidate publication gate.
# Requires an existing, unexpired lease bound to the exact commit/branch/operation.
# It never mints leases; publication authorization must come from the founder
# through the documented administrative setup/acquisition process.
set -euo pipefail

STORE=""
PRINCIPAL=""
LEASE_FILE=""
REMOTE=""
BRANCH=""
GATE="./bin/publishgate"

while [[ $# -gt 0 ]]; do
  case "$1" in
    --store) STORE="$2"; shift 2 ;;
    --principal) PRINCIPAL="$2"; shift 2 ;;
    --lease-file) LEASE_FILE="$2"; shift 2 ;;
    --remote) REMOTE="$2"; shift 2 ;;
    --branch) BRANCH="$2"; shift 2 ;;
    --gate) GATE="$2"; shift 2 ;;
    *) echo "unknown argument: $1" >&2; exit 2 ;;
  esac
done

for v in STORE PRINCIPAL LEASE_FILE REMOTE BRANCH; do
  [[ -n "${!v}" ]] || { echo "missing --${v,,}" >&2; exit 2; }
done
[[ -x "$GATE" ]] || { echo "missing gate binary: $GATE" >&2; exit 2; }

COMMIT_BEFORE="$(git rev-parse HEAD)"
COMMIT_NOW="$(git rev-parse HEAD)"
[[ "$COMMIT_BEFORE" == "$COMMIT_NOW" ]] || { echo "commit moved during publication" >&2; exit 1; }

LEASE_ID="$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1]))["leaseId"])' "$LEASE_FILE")"
FENCING="$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1]))["fencing"])' "$LEASE_FILE")"
LEASE_SCOPE="$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1]))["scope"])' "$LEASE_FILE")"
LEASE_REV="$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1]))["revision"])' "$LEASE_FILE")"
EXPECTED_SCOPE="repo:AIFreedomTrustFederation/AIFT-OS/push/${BRANCH}"

[[ "$LEASE_REV" == "$COMMIT_BEFORE" ]] || { echo "lease revision $LEASE_REV != commit $COMMIT_BEFORE" >&2; exit 1; }
[[ "$LEASE_SCOPE" == "$EXPECTED_SCOPE" ]] || { echo "lease scope $LEASE_SCOPE != $EXPECTED_SCOPE" >&2; exit 1; }

"$GATE" verify \
  --store "$STORE" --principal "$PRINCIPAL" --lease-id "$LEASE_ID" \
  --fencing "$FENCING" --scope "$LEASE_SCOPE" --revision "$COMMIT_BEFORE" \
  --operation git:push >/tmp/publish-verify.json

set +e
git push "$REMOTE" "$BRANCH" 2>&1 | tee /tmp/publish-push.log
PUSH_RC=${PIPESTATUS[0]}
set -e

if [[ $PUSH_RC -eq 0 ]]; then RESULT="success"; else RESULT="failed"; fi
DIGEST="sha256:$(printf '%s|%s|%s|%s|%s' "$COMMIT_BEFORE" "$BRANCH" "$REMOTE" "$RESULT" "$(date -u +%Y-%m-%dT%H:%M:%SZ)" | sha256sum | cut -d' ' -f1)"

"$GATE" record \
  --store "$STORE" --principal "$PRINCIPAL" --lease-id "$LEASE_ID" \
  --fencing "$FENCING" --revision "$COMMIT_BEFORE" \
  --kind publication --digest "$DIGEST" --result "$RESULT" \
  --summary "push ${BRANCH}@${COMMIT_BEFORE:0:12} to ${REMOTE}" >/tmp/publish-record.json

exit "$PUSH_RC"
