#!/usr/bin/env bash
# no-harness: self-contained test runner; builds into a private temp dir and runs the acceptance test in an isolated namespace, no AIFT state mutation.
# Run the Holographic Federation offline acceptance slice with no external
# network: an unprivileged user+network namespace that contains only loopback.
#
# The test itself asserts the isolation (AIFT_HOLO_REQUIRE_OFFLINE=1 makes it
# fail if external TCP or DNS works). If unprivileged namespaces are not
# available on this host the script exits non-zero instead of silently running
# online. Optional: AIFT_HOLO_RECEIPT=/path/receipt.json writes the receipt.
set -euo pipefail

root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
work="$(mktemp -d "${TMPDIR:-/tmp}/aift-holo.XXXXXX")"
trap 'rm -rf "$work"' EXIT

cd "$root"
CGO_ENABLED=0 go build -o "$work/aift" ./cmd/aift
go test -c -o "$work/holographic.test" ./tests/holographic

if ! command -v unshare >/dev/null 2>&1 || ! unshare -rn true 2>/dev/null; then
  echo "holographic-offline-acceptance: unprivileged network namespaces unavailable; offline isolation NOT enforced" >&2
  exit 2
fi

receipt="${AIFT_HOLO_RECEIPT:-}"
unshare -rn env AIFT_HOLO_BIN="$work/aift" AIFT_HOLO_REQUIRE_OFFLINE=1 AIFT_HOLO_RECEIPT="$receipt" \
  sh -c 'ip link set lo up 2>/dev/null || true; cd "$1" && "$2" -test.v -test.count=1' _ "$root/tests/holographic" "$work/holographic.test"
