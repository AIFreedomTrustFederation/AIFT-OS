#!/usr/bin/env bash

umask 077

export PATH="$HOME/.local/bin:$PATH"
export RCLONE_CONFIG="$HOME/.aift/federation-bridge/private/cloud-rclone.conf"

STATE="$HOME/.aift/federation-identity"
ROOT="aift-bridge:AIFT-Federation-Bridge/identity-v1"

NODE=cloud
PEER=termux

EXPECTED_PEER="${AIFT_TERMUX_FINGERPRINT:-}"

mkdir -p "$STATE/reports"
chmod 700 "$STATE"

REPORT="$STATE/reports/AIFT-IDENTITY-V1-cloud-$(date -u +%Y%m%dT%H%M%SZ)-$$.txt"

(
    set -euo pipefail

    echo "=== AIFT CLOUD FEDERATION IDENTITY ==="
    date -u

    echo "NODE=$NODE"
    echo "PEER=$PEER"
    echo "PRIVATE_KEY_EXPORT=DISABLED"
    echo "REMOTE_EXECUTION=DISABLED"
    echo "PAID_RESOURCE_PROVISIONING=DISABLED"
    echo "OAUTH_RECONFIGURATION=DISABLED"

    echo "=== DEPENDENCY VERIFICATION ==="

    for CMD in openssl rclone flock timeout sha256sum; do
        if command -v "$CMD" >/dev/null; then
            echo "$CMD=AVAILABLE"
        else
            echo "DEPENDENCY_MISSING=$CMD"
            exit 1
        fi
    done

    openssl version

    if [[ ! -s "$RCLONE_CONFIG" ]]; then
        echo "STATUS=EXISTING_OAUTH_CONFIG_MISSING"
        exit 1
    fi

    exec 9>"$STATE/identity.lock"

    flock -n 9 || {
        echo "STATUS=IDENTITY_ALREADY_RUNNING"
        exit 75
    }

    TMP="$(mktemp -d "$STATE/session.XXXXXXXX")"
    trap 'rm -rf "$TMP"' EXIT

    fingerprint() {
        openssl pkey -pubin -in "$1" -outform DER |
            sha256sum | awk '{print $1}'
    }

    transfer() {
        timeout 90 rclone copyto \
            --retries 1 --checksum "$@"
    }

    echo "=== EXISTING TRANSPORT AUTHORIZATION ==="

    timeout 45 rclone lsf \
        aift-bridge:AIFT-Federation-Bridge \
        --max-depth 1 >/dev/null

    echo "TRANSPORT_AUTHORIZATION=PASS"

    KEY="$STATE/private.pem"

    echo "=== PERMANENT CLOUD IDENTITY ==="

    if [[ ! -e "$KEY" ]]; then

        openssl genpkey -algorithm ED25519 \
            -out "$TMP/private.pem"

        chmod 600 "$TMP/private.pem"
        mv "$TMP/private.pem" "$KEY"

        echo "NODE_KEY=CREATED"

    else

        echo "NODE_KEY=PRESERVED"

    fi

    chmod 600 "$KEY"

    openssl pkey -in "$KEY" -pubout \
        -out "$TMP/public.pem"

    FP="$(fingerprint "$TMP/public.pem")"

    echo "LOCAL_FINGERPRINT=$FP"

    printf 'AIFT-NODE-IDENTITY-V1\nNODE=%s\nKEY_SHA256=%s\n' \
        "$NODE" "$FP" > "$TMP/proof.txt"

    openssl pkeyutl -sign -rawin \
        -inkey "$KEY" \
        -in "$TMP/proof.txt" \
        -out "$TMP/proof.sig"

    openssl pkeyutl -verify -rawin -pubin \
        -inkey "$TMP/public.pem" \
        -in "$TMP/proof.txt" \
        -sigfile "$TMP/proof.sig"

    echo "LOCAL_SIGNATURE=PASS"

    echo "=== CLOUD IDENTITY PUBLICATION ==="

    for FILE in public.pem proof.txt proof.sig; do

        transfer --immutable \
            "$TMP/$FILE" \
            "$ROOT/$NODE/$FILE"

        transfer \
            "$ROOT/$NODE/$FILE" \
            "$TMP/readback-$FILE"

        cmp "$TMP/$FILE" "$TMP/readback-$FILE"

    done

    echo "IDENTITY_PUBLICATION=PASS"
    echo "IDENTITY_READBACK=PASS"

    echo "=== TERMUX PEER VERIFICATION ==="

    mkdir -p "$TMP/peer"

    for FILE in public.pem proof.txt proof.sig; do

        if ! transfer \
            "$ROOT/$PEER/$FILE" \
            "$TMP/peer/$FILE"
        then
            echo "STATUS=PEER_IDENTITY_UNAVAILABLE"
            exit 2
        fi

    done

    PEER_FP="$(fingerprint "$TMP/peer/public.pem")"

    echo "PEER_FINGERPRINT=$PEER_FP"
    echo "EXPECTED_PEER_FINGERPRINT=$EXPECTED_PEER"

    if [[ "$PEER_FP" != "$EXPECTED_PEER" ]]; then
        echo "STATUS=PEER_FINGERPRINT_MISMATCH"
        exit 3
    fi

    echo "PEER_FINGERPRINT_MATCH=PASS"

    printf 'AIFT-NODE-IDENTITY-V1\nNODE=%s\nKEY_SHA256=%s\n' \
        "$PEER" "$PEER_FP" > "$TMP/expected.txt"

    cmp "$TMP/expected.txt" "$TMP/peer/proof.txt"

    openssl pkeyutl -verify -rawin -pubin \
        -inkey "$TMP/peer/public.pem" \
        -in "$TMP/peer/proof.txt" \
        -sigfile "$TMP/peer/proof.sig"

    echo "PEER_SIGNATURE=PASS"

    echo "=== PERSISTENT PEER TRUST ==="

    PIN="$STATE/trusted-termux.sha256"

    if [[ -f "$PIN" ]]; then

        if [[ "$(cat "$PIN")" != "$PEER_FP" ]]; then
            echo "STATUS=EXISTING_TRUST_MISMATCH"
            exit 3
        fi

    else

        printf '%s\n' "$PEER_FP" > "$TMP/trusted.sha256"
        chmod 600 "$TMP/trusted.sha256"
        mv "$TMP/trusted.sha256" "$PIN"

    fi

    echo "PEER_IDENTITY=TRUSTED"
    echo "PERSISTENT_PEER_TRUST=PASS"
    echo "STATUS=CLOUD_IDENTITY_VERIFICATION_PASS"

) 2>&1 | tee "$REPORT"

RESULTS=("${PIPESTATUS[@]}")
RESULT="${RESULTS[0]}"

if [[ "${RESULTS[1]}" != 0 ]]; then
    echo "REPORT_WRITE=FAIL"
    exit 1
fi

{
    echo "OPERATION_EXIT_CODE=$RESULT"
    date -u
    echo "=== CLOUD IDENTITY REPORT COMPLETE ==="
} | tee -a "$REPORT"

echo "REPORT_WRITE=PASS"
echo "REPORT=$REPORT"

sha256sum "$REPORT"

cp "$REPORT" "$HOME/AIFT-CLOUD-LATEST-REPORT.txt"

cloudshell download "$REPORT" || true

exit "$RESULT"
