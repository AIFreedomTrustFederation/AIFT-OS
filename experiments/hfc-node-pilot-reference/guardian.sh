#!/data/data/com.termux/files/usr/bin/bash

set -uo pipefail
umask 077

ROOT="$HOME/.aift/lifecycle"
LOG="$ROOT/guardian.log"

exec 9>"$ROOT/guardian.lock"
flock -n 9 || exit 0

log() {
    printf '[%s] %s\n' \
        "$(date '+%F %T')" "$*" >> "$LOG"
}

authenticated_adb() {
    local serial status rest

    while read -r serial status rest; do
        [[ "$status" == device ]] || continue
        [[ "$serial" =~ ^127\.0\.0\.1:[0-9]+$ ]] ||
            continue

        if timeout 3 adb -s "$serial" shell id \
            2>/dev/null | grep -q 'uid=2000(shell)'
        then
            printf '%s\n' "$serial"
            return 0
        fi
    done < <(timeout 4 adb devices 2>/dev/null)

    return 1
}

LAST=""
COUNT=0

log "LIFECYCLE_GUARDIAN_STARTED"

while [[ ! -f "$ROOT/disabled" ]]; do

    TARGET=$(authenticated_adb || true)
    DAEMON=$(getprop init.svc.adbd)

    if [[ -n "$TARGET" ]]; then
        CURRENT="HEALTHY"
    elif [[ "$DAEMON" == running ]]; then
        CURRENT="RECONNECTING"
    else
        CURRENT="INTERVENTION_REQUIRED"
    fi

    if [[ "$CURRENT" != "$LAST" ]]; then
        log "CONNECTION_STATUS=$CURRENT"
        LAST="$CURRENT"
    fi

    printf '%s\n' "$CURRENT" > "$ROOT/status.tmp"
    mv "$ROOT/status.tmp" "$ROOT/status"

    # Existing Guardian remains the sole port scanner.

    if [[ -x "$HOME/aift-adb-guardian.sh" ]] &&
       ! pgrep -f "[a]ift-adb-guardian.sh" >/dev/null
    then
        nohup bash "$HOME/aift-adb-guardian.sh" \
            >/dev/null 2>&1 </dev/null &

        log "ADB_GUARDIAN_START_REQUESTED"
    fi

    # Lightweight memory monitoring once per minute.

    if (( COUNT % 4 == 0 )); then

        AVAILABLE=$(awk '
            /^MemAvailable:/ {print $2}
        ' /proc/meminfo)

        SWAPFREE=$(awk '
            /^SwapFree:/ {print $2}
        ' /proc/meminfo)

        printf '%s\n' "$AVAILABLE" \
            > "$ROOT/memory-available-kb"

        printf '%s\n' "$SWAPFREE" \
            > "$ROOT/swap-free-kb"

        if [[ "$AVAILABLE" =~ ^[0-9]+$ ]] &&
           (( AVAILABLE < 524288 )); then
            log "MEMORY_PRESSURE_AVAILABLE_KB=$AVAILABLE"
        fi

        date +%s > "$ROOT/heartbeat"

        # Keep logs bounded.

        if [[ -f "$LOG" ]] &&
           (( $(wc -c < "$LOG") > 262144 )); then
            tail -n 300 "$LOG" > "$LOG.tmp"
            mv "$LOG.tmp" "$LOG"
        fi
    fi

    COUNT=$((COUNT + 1))
    sleep 15

done

log "LIFECYCLE_GUARDIAN_STOPPED"
