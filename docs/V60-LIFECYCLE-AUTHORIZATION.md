# V60 P1R authorization safety increment — review candidate

Base: b1d59f65970d393925cc4af2603282763218b20a.

- CLI backup and restore enter the mutation authorization path. Backup is available with a correctly scoped lease. CLI upgrade, restore, recover and destructive removal fail closed pending an authoritative transaction grant. ULP upgrade/restore package paths deny before materializing state.
- Scope: module/<module-id>/<operation>, optionally /worker with a valid parent. Caller Operations only narrows that scope. Restart includes stop/start; non-destructive removal includes stop. No implicit remove-data grant.
- Initial upgrade admission precedes backup and staging. Interrupted removal requires fresh authorization, including a destructive cleanup grant when applicable. Idempotent requests still authorize. State module identity mismatches fail closed. Restore retains artifact digest.
- Added regression cases for cross-module scope, caller-expanded and empty operation lists, CLI backup and transaction denial, unauthorized upgrade before backup and interrupted removal.
- Remaining: authenticated caller and trusted store/spec roots; grants covering exact source/target artifacts and approved configuration; protected process identity, consistent quiesced DB snapshots, transaction-wide locking, crash-safe rollback, independently verified authorization. Complete real CLI and persistent module drills only after the corresponding grants are available.

This is deliberately a narrow fail-closed safety increment. No full lifecycle CLI acceptance, physical commissioning, production authorization or distributed enforcement claimed. Existing fixture-only StaticAuthorizer is not a production credential.
