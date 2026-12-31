#!/usr/bin/env bash

set -o pipefail
set +x
umask 077

export PATH="$HOME/.local/bin:$PATH"

STATE="$HOME/.aift/federation-bridge"
REMOTE="aift-bridge:AIFT-Federation-Bridge"
STAMP="$(date -u +%Y%m%dT%H%M%SZ)-$$"

mkdir -p "$STATE/reports" \
         "$STATE/outbox" \
         "$STATE/inbox"

NODE=termux
PEER=cloud

if command -v cloudshell >/dev/null 2>&1; then
    NODE=cloud
    PEER=termux
fi

NAME="AIFT-INTEGRATED-BRIDGE-V4-$NODE-$STAMP.txt"
REPORT="$STATE/reports/$NAME"

if [[ "$NODE" == termux &&
      -w "$HOME/storage/downloads" ]]; then
    REPORT="$HOME/storage/downloads/$NAME"
fi

rc() {
    timeout 90 rclone "$@"
}

worker_audit() {

    echo "=== EXISTING DEBUGGING WORKERS ==="

    ps -ef | awk '
    /[b]ash/ {
        if ($0 ~ /\/supervisor\.sh([[:space:]]|$)/)
            print "SUPERVISOR_PID=" $2
        if ($0 ~ /\/guardian\.sh([[:space:]]|$)/)
            print "GUARDIAN_PID=" $2
        if ($0 ~ /\/aift-adb-guardian\.sh([[:space:]]|$)/)
            print "ADB_GUARDIAN_PID=" $2
        if ($0 ~ /\/aift-deferred-forensics\.sh([[:space:]]|$)/)
            print "DEFERRED_FORENSICS_PID=" $2
        if ($0 ~ /\/aift-memory-retention-v3\.sh([[:space:]]|$)/)
            print "RETENTION_MONITOR_PID=" $2
    }'

    echo "=== LIFECYCLE STATUS ==="

    if command -v aift-status >/dev/null; then
        timeout 10 aift-status
    else
        echo "LIFECYCLE_STATUS_COMMAND=MISSING"
    fi

    echo "=== ADB AUTHORIZATION ==="

    getprop init.svc.adbd

    if timeout 5 adb shell true >/dev/null 2>&1; then
        echo "ADB_ACCEPTANCE=PASS"
    else
        echo "ADB_ACCEPTANCE=UNAVAILABLE"
        echo "RECOVERY_OWNER=EXISTING_ADB_GUARDIAN"
    fi

    echo "=== INSTALLED COMPONENTS ==="

    for FILE in \
        "$HOME/.aift/lifecycle/supervisor.sh" \
        "$HOME/.aift/lifecycle/guardian.sh" \
        "$HOME/.aift/lifecycle/on-termux-open.sh" \
        "$HOME/aift-adb-guardian.sh" \
        "$HOME/adb-auto-connect.sh" \
        "$HOME/aift-deferred-forensics.sh" \
        "$HOME/aift-memory-policy-v3.sh" \
        "$HOME/aift-memory-retention-v3.sh"
    do
        if [[ -f "$FILE" ]]; then
            if bash -n "$FILE" 2>/dev/null; then
                echo "$(basename "$FILE")=SYNTAX_PASS"
            else
                echo "$(basename "$FILE")=SYNTAX_FAIL"
            fi
        else
            echo "$(basename "$FILE")=NOT_FOUND"
        fi
    done

    echo "=== PERSISTENT DIAGNOSTIC QUEUE ==="

    if [[ -e "$HOME/.aift/diagnostics/memory-policy.pending" ]]; then
        echo "MEMORY_POLICY_JOB=PENDING"
    else
        echo "MEMORY_POLICY_JOB=NOT_QUEUED"
    fi

    echo "=== RETENTION MONITOR RESULTS ==="

    LATEST="$(ls -t \
        "$HOME/storage/downloads"/AIFT-MEMORY-RETENTION-V3-*.txt \
        2>/dev/null | head -n 1)"

    if [[ -n "$LATEST" ]]; then
        echo "RETENTION_REPORT=$(basename "$LATEST")"

        grep -E \
        '^(TOTAL_SAMPLES|ADB_INTERRUPTED_SAMPLES|PROCESS_CONTINUITY_CHANGES|OBSERVATION_COVERAGE|ADB_OBSERVATION_COVERAGE|FINAL_ADB_ACCEPTANCE)=' \
        "$LATEST" || true

        if grep -Fxq \
            '=== RETENTION MONITOR COMPLETE ===' "$LATEST"
        then
            echo "RETENTION_TEST=COMPLETE"
        else
            echo "RETENTION_TEST=INCOMPLETE"
        fi
    fi
}

run() {

    echo "=== AIFT INTEGRATED BRIDGE V4 ==="
    date -u

    echo "NODE=$NODE"
    echo "PEER=$PEER"
    echo "CREDENTIAL_EXPORT=DISABLED"
    echo "WORKER_RESTARTS=DISABLED"
    echo "APPLICATION_TERMINATION=DISABLED"
    echo "SWAP_CHANGES=DISABLED"

    exec 9>"$STATE/bridge.lock"

    if ! flock -n 9; then
        echo "STATUS=BRIDGE_ALREADY_RUNNING"
        return 1
    fi

    if [[ "$NODE" == termux ]]; then
        worker_audit
    fi

    echo "=== RESOURCE AVAILABILITY ==="

    free -h
    df -h "$HOME"

    echo "=== GOOGLE AUTHORIZATION ==="

    if ! command -v rclone >/dev/null; then
        echo "STATUS=RCLONE_MISSING"
        return 1
    fi

    if ! rc lsf "$REMOTE" \
        --max-depth 1 >/dev/null 2>&1
    then
        echo "TRANSPORT_AUTHORIZATION=UNAVAILABLE"
        return 1
    fi

    echo "TRANSPORT_AUTHORIZATION=PASS"

    MANIFEST="$STATE/outbox/$NODE-$STAMP.manifest"

    {
        echo "SCHEMA=AIFT-BRIDGE-V4"
        echo "NODE=$NODE"
        echo "TIMESTAMP=$(date -u +%FT%TZ)"
        echo "ARCHITECTURE=$(uname -m)"
        echo "ORGANIZATION=AIFreedomTrustFederation"

        for TOOL in \
            git gh go node python3 \
            rclone adb gcloud docker \
            gemini llama-server
        do
            if command -v "$TOOL" >/dev/null; then
                echo "CAPABILITY_$TOOL=AVAILABLE"
            fi
        done

        grep -E \
        '^(MemTotal|MemAvailable|SwapTotal|SwapFree):' \
        /proc/meminfo || true

        if [[ "$NODE" == termux ]] &&
           command -v aift-status >/dev/null
        then
            timeout 10 aift-status 2>/dev/null |
                grep -E \
                '^(SUPERVISOR|GUARDIAN|status|ADBD|heartbeat)=' ||
                true
        fi

    } > "$MANIFEST" || return 1

    HASH="$(sha256sum "$MANIFEST" | awk '{print $1}')"
    ARTIFACT="$NODE-$STAMP-$HASH.txt"

    echo "=== FEDERATION PUBLICATION ==="

    rc mkdir "$REMOTE/$NODE" || return 1

    if ! rc copyto "$MANIFEST" \
        "$REMOTE/$NODE/$ARTIFACT" \
        --immutable --checksum
    then
        echo "PUBLICATION=FAIL"
        return 1
    fi

    echo "PUBLICATION=PASS"

    READBACK="$(
        rc cat "$REMOTE/$NODE/$ARTIFACT" |
            sha256sum | awk '{print $1}'
    )" || return 1

    if [[ "$HASH" != "$READBACK" ]]; then
        echo "REMOTE_READBACK=FAIL"
        return 1
    fi

    echo "REMOTE_READBACK=PASS"

    echo "=== PEER DISCOVERY ==="

    DIRECTORIES="$(rc lsf "$REMOTE" \
        --dirs-only --max-depth 1)" || return 1

    if ! grep -Fxq "$PEER/" <<< "$DIRECTORIES"; then
        echo "STATUS=WAITING_FOR_PEER"
        return 2
    fi

    FILES="$(rc lsf "$REMOTE/$PEER" \
        --files-only --max-depth 1)" || return 1

    LATEST="$(
        printf '%s\n' "$FILES" |
        grep -E "^${PEER}-[0-9]{8}T[0-9]{6}Z-[0-9]+-[a-f0-9]{64}\.txt$" |
        sort | tail -n 1
    )"

    if [[ -z "$LATEST" ]]; then
        echo "STATUS=WAITING_FOR_PEER_PUBLICATION"
        return 2
    fi

    TEMP="$(mktemp "$STATE/inbox/.incoming.XXXXXX")" ||
        return 1

    if ! rc cat "$REMOTE/$PEER/$LATEST" \
        --count 65537 > "$TEMP"
    then
        rm -f "$TEMP"
        echo "PEER_DOWNLOAD=FAIL"
        return 1
    fi

    EXPECTED="${LATEST##*-}"
    EXPECTED="${EXPECTED%.txt}"
    ACTUAL="$(sha256sum "$TEMP" | awk '{print $1}')"

    if [[ "$EXPECTED" != "$ACTUAL" ]] ||
       [[ "$(wc -c < "$TEMP")" -gt 65536 ]] ||
       ! grep -Fxq "NODE=$PEER" "$TEMP"
    then
        rm -f "$TEMP"
        echo "PEER_INTEGRITY=FAIL"
        return 1
    fi

    mv "$TEMP" "$STATE/inbox/$LATEST" || return 1

    echo "PEER_DOWNLOAD=PASS"
    echo "PEER_INTEGRITY=PASS"
    echo "NODE_SIGNATURE_AUTHENTICATION=PENDING"
    echo "STATUS=EVIDENCE_EXCHANGE_PASS"
}

{
    run
    RESULT=$?

    echo "OPERATION_EXIT_CODE=$RESULT"
    date -u
    echo "=== INTEGRATED ACCEPTANCE REPORT COMPLETE ==="

    exit "$RESULT"

} 2>&1 | tee "$REPORT"

RESULTS=("${PIPESTATUS[@]}")

if [[ "${RESULTS[1]}" == 0 && -s "$REPORT" ]] &&
   grep -Fxq \
   '=== INTEGRATED ACCEPTANCE REPORT COMPLETE ===' "$REPORT"
then
    echo "REPORT_WRITE=PASS"
    echo "REPORT=$REPORT"
    sha256sum "$REPORT"

    if [[ "$NODE" == cloud ]]; then
        cp "$REPORT" "$HOME/AIFT-CLOUD-LATEST-REPORT.txt"
        cloudshell download "$REPORT"
    fi
else
    echo "REPORT_WRITE=FAIL"
    exit 1
fi

exit "${RESULTS[0]}"
