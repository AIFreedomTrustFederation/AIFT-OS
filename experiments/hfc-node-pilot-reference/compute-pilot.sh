#!/usr/bin/env bash

set -o pipefail
umask 077

export PATH="$HOME/.local/bin:$PATH"

STATE="$HOME/.aift/federation-compute"
OUTPUT="$STATE/reports"
NODE=termux

if command -v cloudshell >/dev/null 2>&1; then
    NODE=cloud
elif [[ -w "$HOME/storage/downloads" ]]; then
    OUTPUT="$HOME/storage/downloads"
fi

mkdir -p "$OUTPUT"

REPORT="$OUTPUT/AIFT-COMPUTE-PILOT-V1-$NODE-$(date -u +%Y%m%dT%H%M%SZ)-$$.txt"

{
    echo "=== AIFT DISTRIBUTED COMPUTE PILOT V1 ==="
    date -u

    python3 "$HOME/.local/bin/aift-compute-pilot.py"
    RESULT=$?

    echo "OPERATION_EXIT_CODE=$RESULT"
    echo "=== COMPUTE PILOT REPORT COMPLETE ==="

    exit "$RESULT"

} 2>&1 | tee "$REPORT"

RESULTS=("${PIPESTATUS[@]}")

if [[ "${RESULTS[1]}" != 0 ]]; then
    echo "REPORT_WRITE=FAIL"
    exit 1
fi

echo "REPORT_WRITE=PASS"
echo "REPORT=$REPORT"
sha256sum "$REPORT"

if [[ "$NODE" == cloud ]]; then
    cp "$REPORT" "$HOME/AIFT-CLOUD-LATEST-REPORT.txt"
    cloudshell download "$REPORT" || true
fi

exit "${RESULTS[0]}"
