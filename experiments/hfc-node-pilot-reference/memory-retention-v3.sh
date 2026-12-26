#!/data/data/com.termux/files/usr/bin/bash

umask 077
set -o pipefail

STATE="$HOME/.aift/diagnostics/memory-retention"
LIFECYCLE="$HOME/.aift/lifecycle"

mkdir -p "$STATE"

source "$LIFECYCLE/reporting.sh" || exit 1

REPORT="$(aift_report MEMORY-RETENTION-V3)" || exit 1

exec 9>"$STATE/monitor.lock"

if ! flock -n 9; then
    echo "MONITOR=ALREADY_RUNNING" | tee "$REPORT"
    exit 1
fi

exec >>"$REPORT" 2>&1

PACKAGES=(
    com.openai.chatgpt
    com.termux
    com.google.android.apps.cloudconsole
)

declare -A PREVIOUS

START="$(date +%s)"
DEADLINE=$((START + 2400))

SAMPLES=0
ADB_FAILURES=0
PID_CHANGES=0

ad() {
    timeout 15 adb shell "$@"
}

echo "=== AIFT MEMORY RETENTION V3 ==="
date
echo "MODE=READ_ONLY"
echo "DURATION_SECONDS=2400"
echo "SWAP_CHANGES=DISABLED"
echo "APPLICATION_TERMINATION=DISABLED"
echo "KERNEL_CHANGES=DISABLED"
echo "RECOVERY_OWNER=EXISTING_ADB_GUARDIAN"

snapshot() {
    echo "=== MEMORY RESOURCES ==="

    ad cat /proc/meminfo |
        grep -E \
        '^(MemAvailable|MemFree|SwapTotal|SwapFree|CmaFree):'

    echo "=== MEMORY PRESSURE ==="
    ad cat /proc/pressure/memory

    echo "=== APPLICATION STATUS ==="

    for PACKAGE in "${PACKAGES[@]}"; do

        PID="$(ad pidof "$PACKAGE" 2>/dev/null)"
        RESULT=$?

        if [[ "$RESULT" == 1 && -z "$PID" ]]; then
            PID="NOT_RUNNING"
        elif [[ "$RESULT" != 0 ]]; then
            echo "$PACKAGE=UNKNOWN"
            continue
        fi

        OLD="${PREVIOUS[$PACKAGE]:-UNOBSERVED}"

        echo "$PACKAGE=$PID"

        if [[ "$OLD" != "UNOBSERVED" &&
              "$OLD" != "NOT_RUNNING" &&
              "$OLD" != "$PID" ]]
        then
            echo "PROCESS_CONTINUITY_CHANGED=$PACKAGE"
            echo "PREVIOUS_PID=$OLD"
            echo "CURRENT_PID=$PID"

            PID_CHANGES=$((PID_CHANGES + 1))
        fi

        PREVIOUS[$PACKAGE]="$PID"
    done
}

echo "=== BASELINE EXIT HISTORY ==="

for PACKAGE in "${PACKAGES[@]}"; do
    echo "--- $PACKAGE ---"
    ad dumpsys activity exit-info "$PACKAGE"
done

while true; do

    SAMPLES=$((SAMPLES + 1))

    echo
    echo "=== SAMPLE $SAMPLES ==="
    date

    NOW="$(date +%s)"
    echo "ELAPSED_SECONDS=$((NOW - START))"

    if timeout 5 adb shell true >/dev/null 2>&1; then

        echo "ADB=AUTHORIZED"
        snapshot

    else

        echo "ADB=TEMPORARILY_UNAVAILABLE"
        echo "RECOVERY_DELEGATED_TO_EXISTING_GUARDIAN"

        ADB_FAILURES=$((ADB_FAILURES + 1))

    fi

    if command -v aift-status >/dev/null; then
        timeout 10 aift-status
    fi

    if (( NOW >= DEADLINE )); then
        break
    fi

    sleep 60
done

echo
echo "=== FINAL EXIT HISTORY ==="

if timeout 5 adb shell true >/dev/null 2>&1; then

    for PACKAGE in "${PACKAGES[@]}"; do
        echo "--- $PACKAGE ---"
        ad dumpsys activity exit-info "$PACKAGE"
    done

    echo "=== FINAL LMKD EVENTS ==="
    ad logcat -d -s lmkd:I | tail -n 100

    echo "FINAL_ADB_ACCEPTANCE=PASS"

else
    echo "FINAL_ADB_ACCEPTANCE=BLOCKED"
fi

echo
echo "=== ACCEPTANCE SUMMARY ==="
echo "TOTAL_SAMPLES=$SAMPLES"
echo "ADB_INTERRUPTED_SAMPLES=$ADB_FAILURES"
echo "PROCESS_CONTINUITY_CHANGES=$PID_CHANGES"

if (( ADB_FAILURES > 0 )); then
    echo "OBSERVATION_COVERAGE=PARTIAL"
else
    echo "ADB_OBSERVATION_COVERAGE=COMPLETE"
fi

echo "SWAP_ALLOCATION_UNCHANGED=YES"
echo "APPLICATION_TERMINATION_PERFORMED=NO"
echo "=== RETENTION MONITOR COMPLETE ==="
date

sync "$REPORT" 2>/dev/null || true

