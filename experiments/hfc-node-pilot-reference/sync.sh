#!/usr/bin/env bash

set -o pipefail
umask 077

export PATH="$HOME/.local/bin:$PATH"

STATE="$HOME/.aift/federation-sync"
MODE="${1:-manual}"

mkdir -p "$STATE/reports"

NODE=termux
OUTPUT="$STATE/reports"
BRIDGE="$HOME/.local/bin/aift-bridge-accept"

if command -v cloudshell >/dev/null 2>&1; then
    NODE=cloud
    BRIDGE="$HOME/.local/bin/aift-bridge-cloud"
elif [[ -w "$HOME/storage/downloads" ]]; then
    OUTPUT="$HOME/storage/downloads"
fi

REPORT="$OUTPUT/AIFT-AUTONOMOUS-SYNC-V2-$NODE-$(date +%Y%m%d-%H%M%S)-$$.txt"

run() {
    echo "=== AIFT AUTONOMOUS SYNC V2 ==="
    date
    echo "NODE=$NODE"
    echo "MODE=$MODE"
    echo "SWAP_CHANGES=DISABLED"
    echo "WORKER_RESTARTS=DISABLED"
    echo "CREDENTIAL_EXPORT=DISABLED"

    exec 9>"$STATE/sync.lock"

    if ! flock -n 9; then
        echo "STATUS=SYNC_ALREADY_RUNNING"
        return 75
    fi

    for TOOL in aift-sync aift-federated-run; do
        if [[ -x "$HOME/.local/bin/$TOOL" ]] &&
           bash -n "$HOME/.local/bin/$TOOL"
        then
            echo "$TOOL=INSTALLED"
        else
            echo "$TOOL=MISSING_OR_INVALID"
            return 1
        fi
    done

    if [[ "$NODE" == termux ]]; then
        if grep -Fq 'BEGIN AIFT AUTOMATIC SYNC' \
            "$HOME/.aift/lifecycle/on-termux-open.sh"
        then
            echo "STARTUP_SYNC=INSTALLED"
        else
            echo "STARTUP_SYNC=NOT_INSTALLED"
        fi
    fi

    NOW="$(date +%s)"
    LAST="$(cat "$STATE/last-attempt" 2>/dev/null || echo 0)"

    [[ "$LAST" =~ ^[0-9]+$ ]] || LAST=0

    if [[ "$MODE" == "--startup" ]] &&
       (( NOW - LAST < 300 )); then
        echo "STATUS=RECENT_SYNC_ATTEMPT"
        return 0
    fi

    printf '%s\n' "$NOW" > "$STATE/last-attempt"

    if [[ ! -r "$BRIDGE" ]]; then
        echo "STATUS=BRIDGE_MISSING"
        return 1
    fi

    echo "=== LIVE FEDERATION SYNCHRONIZATION ==="

    bash "$BRIDGE"
    RESULT=$?

    printf '%s\n' "$RESULT" > "$STATE/last-result"

    if [[ "$RESULT" == 0 ]]; then
        date -u +%FT%TZ > "$STATE/last-success"
        echo "FEDERATION_SYNC=PASS"
    else
        echo "FEDERATION_SYNC=INCOMPLETE"
    fi

    return "$RESULT"
}

{
    run
    RESULT=$?

    echo "OPERATION_EXIT_CODE=$RESULT"
    echo "=== AUTONOMOUS SYNC V2 REPORT COMPLETE ==="
    date

    exit "$RESULT"

} 2>&1 | tee "$REPORT"

RESULTS=("${PIPESTATUS[@]}")

if [[ "${RESULTS[1]}" == 0 && -s "$REPORT" ]] &&
   grep -Fxq '=== AUTONOMOUS SYNC V2 REPORT COMPLETE ===' "$REPORT"
then
    echo "REPORT_WRITE=PASS"
    echo "REPORT=$REPORT"
    sha256sum "$REPORT"

    if [[ "$NODE" == cloud ]]; then
        cp "$REPORT" "$HOME/AIFT-CLOUD-LATEST-REPORT.txt"
        cloudshell download "$REPORT" || true
    fi
else
    echo "REPORT_WRITE=FAIL"
    exit 1
fi

exit "${RESULTS[0]}"
