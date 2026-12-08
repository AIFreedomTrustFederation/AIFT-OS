#!/usr/bin/env bash
# no-harness: read-only repository review; writes a local report and does not modify repositories.
set -uo pipefail
umask 077

OUT="$HOME/.local/state/aift-repo-review"
mkdir -p "$OUT"

REPORT="$OUT/repositories-$(date -u +%Y%m%dT%H%M%SZ).txt"

find "$HOME" -name .git -prune -print0 2>/dev/null |
while IFS= read -r -d '' metadata; do

    repo="${metadata%/.git}"

    git -C "$repo" rev-parse HEAD >/dev/null 2>&1 ||
        continue

    echo "========================================"
    echo "REPOSITORY: $repo"
    echo "SIZE: $(du -sh "$repo" 2>/dev/null | cut -f1)"
    echo "HEAD: $(git -C "$repo" rev-parse HEAD)"
    echo "BRANCH: $(git -C "$repo" branch --show-current)"

    echo "LOCAL CHANGES:"
    git -C "$repo" status --short

    echo "COMMITS NOT IN LOCAL REMOTE-TRACKING REFS:"
    git -C "$repo" rev-list \
        --count --all --not --remotes

    echo "LOCAL BRANCHES:"
    git -C "$repo" branch -vv

    echo "STASHES:"
    git -C "$repo" stash list \
        --format='%gd'

    echo "WORKTREES:"
    git -C "$repo" worktree list

    echo "IGNORED FILE STORAGE:"
    git -C "$repo" ls-files \
        --others --ignored --exclude-standard |
        wc -l

    echo

done | tee "$REPORT"

echo "Report: $REPORT"
echo "No repositories deleted or modified."
