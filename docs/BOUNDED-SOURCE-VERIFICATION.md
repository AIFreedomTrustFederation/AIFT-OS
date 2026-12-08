# Bounded source verification (source_verify/1)

This local operator capability uses the existing worker, SQLite queue, lease
fencing, supervisor and receipt ledger. It does not grant new GitHub permissions.
Its input is exactly repo, head (40 lowercase hex), path (fixed root manifest
allowlist) and sha256 (64 lowercase hex). No arbitrary paths, shell, branch
names, source writes, source-body results or automatic integration.

On an authorized host, use a separately obtained expected digest and exact
commit, not a digest supplied by the worker itself:

```sh
python -m federation_automation.service --db /actual/worker.sqlite3 enqueue-source-verify \
  --repo AIFreedomTrustFederation/AIFT-OS --head "$EXACT_SHA" \
  --path README.md --sha256 "$EXPECTED_SHA256"
```

Use the existing configured worker database; admission alone never executes
the task or resumes a paused worker. The same canonical request produces the
same job ID and duplicate admission is a no-op. The existing worker obtains
its repository-scoped READ installation token and retrieves the Git commit,
nonrecursive root tree and regular Git blob, checking response identity, type,
size, completeness, Git blob SHA-1 object identity and byte SHA-256. Limit:
200000 decoded bytes, existing API and supervisor deadlines. No private source
bytes are retained or returned. Root tree and commit identities are API
observations, not independent cryptographic attestations.

The result includes the source commit, path, blob SHA, size, expected and
actual SHA-256 and verified/digest_mismatch. A completed comparison is not
engineering acceptance: mismatches produce FAIL receipts; a verified comparison
is api_read PASS without completion credit. Permanent invalid data/denied
operations retain a dead job; network/rate-limit errors remain retryable.
A repeated identical request never silently revives a terminal job. Inspect
the existing queue result and receipts privately. No new public endpoints;
the existing /api/jobs endpoint must remain on its authorized local boundary.

Owner: Federation Engineering. The local operator CLI is a handoff into the
worker. The OS #196 aggregate observation can see queue counts once integrated,
but does not submit these tasks yet. No browser mutation authority is added.
Rollback: pause admission of this kind and resolve existing jobs before a
reviewed revert; preserve SQLite/receipt data and never delete history to
simulate rollback. Independent Release Owner review and authorized live App
execution are required before operational acceptance.
