#!/data/data/com.termux/files/usr/bin/bash

# BEGIN AIFT AUTOMATIC SYNC
nohup bash "$HOME/.local/bin/aift-sync" --startup     </dev/null >/dev/null 2>&1 &
# END AIFT AUTOMATIC SYNC


STATE="$HOME/.aift/lifecycle"
DIAG="$HOME/.aift/diagnostics"
TRIGGER="${1:-MANUAL}"

source "$STATE/reporting.sh"

REPORT="$(aift_report LIFECYCLE-V4)" || exit 1

{
    echo "=== AIFT LIFECYCLE V4 ==="
    date
    echo "TRIGGER=$TRIGGER"

    echo "SWAP_CHANGES=DISABLED"
    echo "APPLICATION_TERMINATION=DISABLED"

    aift-status 2>&1

    if timeout 5 adb shell true >/dev/null 2>&1; then
        echo "ADB_ACCEPTANCE=PASS"
    else
        echo "ADB_ACCEPTANCE=PENDING"
        echo "RECOVERY_OWNER=EXISTING_ADB_GUARDIAN"

        # Foreground fallback only.
        case "$TRIGGER" in
            MANUAL|INSTALLATION_TEST|SHELL_START)
                if [[ "$(getprop init.svc.adbd)" != "running" ]]; then
                    am start -a \
                      android.settings.APPLICATION_DEVELOPMENT_SETTINGS
                fi
                ;;
        esac
    fi

    if [[ -e "$DIAG/memory-policy.pending" ]]; then

        if flock -n "$DIAG/recovery-handoff.lock" true &&
           flock -n "$DIAG/deferred-forensics.lock" true
        then
            nohup bash "$HOME/aift-deferred-forensics.sh" \
                </dev/null >/dev/null 2>&1 &

            echo "RECOVERY_DISPATCH_PID=$!"
        else
            echo "EXISTING_RECOVERY=PRESERVED"
        fi
    else
        echo "DIAGNOSTIC_QUEUE=EMPTY"
    fi

    echo "=== REPORT COMPLETE ==="
    date

} 2>&1 | tee "$REPORT"

if [[ -s "$REPORT" ]] &&
   grep -q '^=== REPORT COMPLETE ===$' "$REPORT"
then
    echo "DOWNLOAD_VERIFICATION=PASS"
    echo "FILE=$REPORT"
    sha256sum "$REPORT"
fi
