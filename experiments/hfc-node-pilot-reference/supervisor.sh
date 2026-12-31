#!/data/data/com.termux/files/usr/bin/bash

set -uo pipefail

ROOT="$HOME/.aift/lifecycle"

exec 8>"$ROOT/supervisor.lock"
flock -n 8 || exit 0

printf '%s\n' "$$" > "$ROOT/supervisor.pid"

trap 'rm -f "$ROOT/supervisor.pid"' EXIT

while [[ ! -f "$ROOT/disabled" ]]; do

    bash "$ROOT/guardian.sh" 8>&-
    RC=$?

    printf '[%s] GUARDIAN_EXIT=%s\n' \
        "$(date '+%F %T')" "$RC" \
        >> "$ROOT/supervisor.log"

    [[ -f "$ROOT/disabled" ]] && break

    sleep 10

done
