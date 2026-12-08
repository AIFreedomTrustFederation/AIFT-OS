#!/usr/bin/env bash
# no-harness: read-only repository discovery; writes a timestamped evidence directory and does not modify repositories.
set -Eeuo pipefail

ROOT="${AIFT_ROOT:-$HOME/AIFT-Federation}"
STAMP="$(date -u +%Y%m%dT%H%M%SZ)"
OUT="$ROOT/evidence/discovery-$STAMP"

mkdir -p "$OUT"

for repo in "$ROOT"/repos/*; do
    [[ -d "$repo/.git" ]] || continue

    name="$(basename "$repo")"

    echo "Inspecting $name"

    (
        cd "$repo"

        echo "REPOSITORY: $name"
        echo "COMMIT: $(git rev-parse HEAD)"
        echo

        git ls-tree -r --name-only HEAD |
        grep -Ei \
        'automation|supervisor|worker|watchdog|acceptance|recovery|deploy|bootstrap|install|manifest|attestation|AGENTS.md|aift.repo.json|Makefile|pyproject.toml|package.json|Cargo.toml|go.mod|compose.*ya?ml' \
        || true

    ) > "$OUT/$name.txt"
done

echo "========== DISCOVERY COMPLETE =========="
echo "Evidence: $OUT"

grep -Ei \
    'automation|supervisor|acceptance|watchdog' \
    "$OUT"/*.txt || true
