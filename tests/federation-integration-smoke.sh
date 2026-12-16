#!/usr/bin/env sh
set -eu

ROOT="${AIFT_ROOT:-$HOME/AIFT}"
OS="${AIFT_OS_HOME:-$ROOT/AIFT-OS}"
BIN="$OS/bin/aiftd"

cd "$OS" || exit 1

go test ./...
go build -o "$BIN" ./cmd/aift
chmod +x "$BIN"

AIFT_FEDERATION_ARTIFACT_TEST=1 go test ./internal/federation -run TestWritesIntegrationArtifacts -count=1

"$ROOT/aift" repo list >/dev/null
"$ROOT/aift" repo inspect AIFT-OS >/dev/null
"$ROOT/aift" workflow list >/dev/null
"$ROOT/aift" federation scan >/dev/null
"$ROOT/aift" federation graph >/dev/null
"$ROOT/aift" federation verify >/dev/null

python3 -m unittest discover -s tools/federation-index -p 'test_*.py'

python3 tools/living-genome/validate.py --check-index
python3 -m unittest discover -s tools/living-genome -p 'test_*.py'
python3 tools/federation-index/build_branch_pr_index.py --out registry/federation-branch-pr-index.json
test -f registry/federation-branch-pr-index.json

test -f registry/federation-snapshot.json
test -f registry/workflows.json

echo "OK: federation integration smoke passed"
