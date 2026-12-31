#!/data/data/com.termux/files/usr/bin/bash

set -uo pipefail
umask 077

STATE="$HOME/.aift/adb-guardian"
LOG="$STATE/guardian.log"
DISCOVERY="$HOME/adb-auto-connect.sh"

mkdir -p "$STATE"

exec 9>"$STATE/guardian.lock"

if ! flock -n 9; then
    echo "ADB Guardian already running."
    exit 0
fi

unset ANDROID_SERIAL

log() {
    printf '[%s] %s\n' \
        "$(date '+%Y-%m-%d %H:%M:%S')" "$*" |
        tee -a "$LOG"
}

select_transport() {
    local serial status rest

    while read -r serial status rest; do
        [[ "$status" == device ]] || continue
        [[ "$serial" == 127.0.0.1:* ]] || continue

        if timeout 8 adb -s "$serial" shell id \
            2>/dev/null | grep -q 'uid=2000(shell)'
        then
            printf '%s\n' "$serial"
            return 0
        fi

    done < <(adb devices | tr -d '\r')

    return 1
}

remove_offline() {
    local serial status rest

    while read -r serial status rest; do
        [[ "$status" == offline ]] || continue
        [[ "$serial" == 127.0.0.1:* ]] || continue

        adb disconnect "$serial" >/dev/null 2>&1
        log "REMOVED_OFFLINE=$serial"

    done < <(adb devices | tr -d '\r')
}

log "AIFT ADB GUARDIAN STARTED"

adb start-server || exit 1

LAST=""
DELAY=2

while true; do

    TARGET=$(select_transport || true)

    if [[ -n "$TARGET" ]]; then

        printf '%s\n' "$TARGET" > "$STATE/target.tmp"
        mv "$STATE/target.tmp" "$STATE/target"

        if [[ "$TARGET" != "$LAST" ]]; then
            log "CONNECTED=$TARGET"
            remove_offline
        fi

        LAST="$TARGET"
        DELAY=2

    else

        rm -f "$STATE/target"
        LAST=""

        log "CONNECTION_LOST"

        if [[ "$(getprop init.svc.adbd)" == stopped ]]; then

            log "ANDROID_DEBUGGING_DAEMON_STOPPED"

        elif [[ -s "$DISCOVERY" ]]; then

            log "AUTOMATIC_RECOVERY_STARTED"

            timeout 120 bash "$DISCOVERY" >> "$LOG" 2>&1

            TARGET=$(select_transport || true)

            if [[ -n "$TARGET" ]]; then
                log "RECOVERY_SUCCESS=$TARGET"
                DELAY=2
                continue
            else
                log "RECOVERY_PENDING"
            fi

        else

            log "DISCOVERY_SCRIPT_MISSING"

        fi

        DELAY=$((DELAY * 2))
        (( DELAY > 60 )) && DELAY=60

    fi

    if [[ -f "$LOG" ]]; then
        SIZE=$(wc -c < "$LOG")

        if (( SIZE > 1048576 )); then
            tail -n 500 "$LOG" > "$LOG.tmp"
            mv "$LOG.tmp" "$LOG"
        fi
    fi

    sleep "$DELAY"

done
