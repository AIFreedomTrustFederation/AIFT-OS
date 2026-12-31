#!/usr/bin/env bash

umask 077
export PATH="$HOME/.local/bin:$PATH"

STATE="$HOME/.aift/federation-identity"
ROOT="aift-bridge:AIFT-Federation-Bridge/identity-v1"

NODE=termux
PEER=cloud

mkdir -p "$STATE/reports"
chmod 700 "$STATE"

OUT="$STATE/reports"

if command -v cloudshell >/dev/null 2>&1; then
    NODE=cloud
    PEER=termux
    export RCLONE_CONFIG="$HOME/.aift/federation-bridge/private/cloud-rclone.conf"
elif [[ -w "$HOME/storage/downloads" ]]; then
    OUT="$HOME/storage/downloads"
fi

REPORT="$OUT/AIFT-IDENTITY-V1-$NODE-$(date -u +%Y%m%dT%H%M%SZ)-$$.txt"

(
    set -euo pipefail

    echo "=== AIFT FEDERATION IDENTITY V1 ==="
    date -u
    echo "NODE=$NODE"
    echo "PEER=$PEER"
    echo "PRIVATE_KEY_EXPORT=DISABLED"
    echo "REMOTE_EXECUTION=DISABLED"

    for CMD in openssl rclone flock timeout sha256sum; do
        command -v "$CMD" >/dev/null || {
            echo "DEPENDENCY_MISSING=$CMD"
            exit 1
        }
    done

    exec 9>"$STATE/identity.lock"
    flock -n 9 || exit 75

    TMP="$(mktemp -d "$STATE/session.XXXXXXXX")"
    trap 'rm -rf "$TMP"' EXIT

    fingerprint() {
        openssl pkey -pubin -in "$1" -outform DER |
            sha256sum | awk '{print $1}'
    }

    transfer() {
        timeout 60 rclone copyto \
            --retries 1 --checksum "$@"
    }

    KEY="$STATE/private.pem"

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

    for FILE in public.pem proof.txt proof.sig; do
        transfer --immutable \
            "$TMP/$FILE" "$ROOT/$NODE/$FILE"

        transfer "$ROOT/$NODE/$FILE" \
            "$TMP/readback-$FILE"

        cmp "$TMP/$FILE" "$TMP/readback-$FILE"
    done

    echo "IDENTITY_PUBLICATION=PASS"
    echo "IDENTITY_READBACK=PASS"

    mkdir -p "$TMP/peer"

    for FILE in public.pem proof.txt proof.sig; do
        if ! transfer "$ROOT/$PEER/$FILE" \
            "$TMP/peer/$FILE"
        then
            echo "STATUS=PEER_IDENTITY_UNAVAILABLE"
            exit 2
        fi
    done

    PEER_FP="$(fingerprint "$TMP/peer/public.pem")"

    echo "PEER_FINGERPRINT=$PEER_FP"

    printf 'AIFT-NODE-IDENTITY-V1\nNODE=%s\nKEY_SHA256=%s\n' \
        "$PEER" "$PEER_FP" > "$TMP/expected.txt"

    cmp "$TMP/expected.txt" "$TMP/peer/proof.txt"

    openssl pkeyutl -verify -rawin -pubin \
        -inkey "$TMP/peer/public.pem" \
        -in "$TMP/peer/proof.txt" \
        -sigfile "$TMP/peer/proof.sig"

    echo "PEER_SIGNATURE=PASS"

    PIN="$STATE/trusted-$PEER.sha256"

    if [[ -f "$PIN" ]]; then
        if [[ "$(cat "$PIN")" != "$PEER_FP" ]]; then
            echo "STATUS=PEER_IDENTITY_MISMATCH"
            exit 3
        fi

        echo "PEER_IDENTITY=TRUSTED"
        echo "STATUS=IDENTITY_VERIFICATION_PASS"
    else
        echo "PEER_IDENTITY=UNPINNED"
        echo "STATUS=SIGNATURE_VALID_TRUST_PENDING"
    fi

) 2>&1 | tee "$REPORT"

RESULTS=("${PIPESTATUS[@]}")
RESULT="${RESULTS[0]}"

if [[ "${RESULTS[1]}" != 0 ]]; then
    exit 1
fi

{
    echo "OPERATION_EXIT_CODE=$RESULT"
    echo "=== FEDERATION IDENTITY REPORT COMPLETE ==="
} | tee -a "$REPORT"

echo "REPORT=$REPORT"
sha256sum "$REPORT"

if [[ "$NODE" == cloud ]]; then
    cp "$REPORT" "$HOME/AIFT-CLOUD-LATEST-REPORT.txt"
    cloudshell download "$REPORT" || true
fi

exit "$RESULT"
