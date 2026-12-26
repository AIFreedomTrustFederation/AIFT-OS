#!/usr/bin/env bash

if (( $# == 0 )); then
    echo "Usage: aift-federated-run COMMAND [ARGS...]"
    exit 64
fi

"$@"
RESULT=$?

echo "ORIGINAL_OPERATION_EXIT_CODE=$RESULT"

bash "$HOME/.local/bin/aift-sync"
SYNC_RESULT=$?

echo "FEDERATION_SYNC_EXIT_CODE=$SYNC_RESULT"

exit "$RESULT"
