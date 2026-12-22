# `internal/aloha` — ALOHA-001.1 Reusable Reasoning Contracts for AIFT-OS

**Status:** `proposed` (`proposed_prototype_not_commissioned`)  
**Companion Portal Implementation:** `AIFreedomTrustFederation/c-848263` PR `#46`  
**Canonical Authority Reconciliation:** `AIFT-OS` V14 Atomic Monolithic0de (`PR #252`)

## Purpose

This package ports the reusable **ALOHA-001.1** reasoning, epistemic, provenance, untrusted-prompt envelope, and replay-bound peer deliberation contracts into `AIFT-OS` so Go services and native Federation agents share identical protocol definitions without duplicating canonical authority.

## Non-Duplication & Fail-Closed Authority Guarantee

- `internal/aloha` **never implements a parallel authority or lease engine**.
- All protected execution requests flow exclusively through `AuthorityAdapter.ExecuteTransaction`, whose request and receipt fields align 1:1 with canonical `AIFT-OS` V14 Monolithic0de (`StandardLeaseDuration = 600s`, `TemporalSkewTolerance = 2m`, monotonic fencing, holder/scope/resource/revision binding, CAS resource revision, idempotency key, and non-author independent verification).
- Reasoning and `UntrustedDataEnvelope` always enforce `HasExecutableAuthority: false`.
- Arbitrary raw strings passed to `VerifyEvidenceProvenance` remain strictly `unverified_reference` and never elevate claims to `scientific_evidence`.

## Verification Command (Hosted Go CI / AIFT-OS Workstation)

```bash
go test -v ./internal/aloha/...
```
