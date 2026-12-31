#!/data/data/com.termux/files/usr/bin/bash

STATE="$HOME/.aift/lifecycle"
DIAG="$HOME/.aift/diagnostics"
PENDING="$DIAG/memory-policy.pending"
DONE="$DIAG/memory-policy.complete"

mkdir -p "$DIAG"

source "$STATE/reporting.sh"

REPORT="$(aift_report PERMANENT-RECOVERY)" || exit 1
exec >>"$REPORT" 2>&1

echo "=== AIFT PERMANENT RECOVERY V4 ==="
date

exec 8>"$DIAG/recovery-handoff.lock"

if ! flock -n 8; then
    echo "RECOVERY=ALREADY_RUNNING"
    echo "=== REPORT COMPLETE ==="
    exit 0
fi

exec 9>"$DIAG/deferred-forensics.lock"

echo "ACQUIRING_EXISTING_RECOVERY_LOCK"

# Allow an older diagnostic to finish naturally.
flock 9

echo "RECOVERY_LOCK=ACQUIRED"
echo "DIAGNOSTIC_EXPIRATION=DISABLED"

if [[ ! -e "$PENDING" ]]; then
    echo "NO_PENDING_DIAGNOSTICS"
    echo "=== REPORT COMPLETE ==="
    exit 0
fi

while [[ -e "$PENDING" ]]; do

    if timeout 5 adb shell true >/dev/null 2>&1; then

        echo "$(date) AUTHORIZED_ADB=AVAILABLE"

        CAPTURE="$(mktemp)" || exit 1

        bash "$HOME/aift-memory-policy-v3.sh" \
            >"$CAPTURE" 2>&1

        RESULT=$?

        if [[ "$RESULT" -eq 0 ]] &&
           grep -q '^PROBE_EXIT_CODE=0$' "$CAPTURE" &&
           grep -q '^=== POLICY INVESTIGATION COMPLETE ===$' "$CAPTURE"
        then
            echo "MEMORY_POLICY_DIAGNOSTIC=COMPLETE"
            date > "$DONE"
            rm -f "$PENDING" "$CAPTURE"
            break
        fi

        echo "DIAGNOSTIC=INCOMPLETE_RETRY_REQUIRED"
        rm -f "$CAPTURE"

    else
        echo "$(date) WAITING_FOR_AUTHORIZED_ADB"
        echo "RECOVERY_OWNER=EXISTING_ADB_GUARDIAN"
    fi

    sleep 60
done

echo "=== REPORT COMPLETE ==="
date
