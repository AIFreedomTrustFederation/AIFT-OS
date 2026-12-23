# Qrypt — native cryptographic objects and recovery

Status: development candidate; not production cryptographic acceptance. Qrypt is the AIFT-OS module for context-bound cryptographic objects, identity material and recovery primitives proposed for use by FractalHub. It provides neither economic authority nor an authenticated network or deployed vault service.

## Source contract

- [Envelope](qrypt/envelope.go): version 1, ML-KEM-768 / HKDF-SHA384 / AES-256-GCM, with explicit metadata/context binding. These are standard algorithm primitives; their composition, encoding, domain separation and failure behavior are Federation-specific and require independent review.
- [Signed objects](qrypt/object.go): versioned, domain-bound envelope and proof, SHA-384 content address over the serialized signed object, 8 MiB plaintext limit and bounded context/signer fields. A content address is not a signature or authorization.
- [Signatures](qrypt/signature.go): allowlisted ML-DSA-65, ML-DSA-87 and SLH-DSA-SHA2-256s, suite/context-bound versioned payload, 16 MiB message limit. Reject wrong suite, context, malformed encoding and tampering. Algorithm agility requires a reviewed compatibility/migration policy rather than accepting arbitrary suite identifiers.
- [Sovereign vault](qrypt/vault.go): versioned AES-256-GCM recovery-key-protected local identity record with bounded vault size (1 MiB), explicit holder and key lifecycle. No key material belongs in repository evidence.
- [Archive manifests](qrypt/archive_manifest.go), [streams](qrypt/archive_stream.go) and [restore](qrypt/archive_restore.go): bounded candidate storage and recovery formats; verify hashes, signature/context and restore constraints before use. Integration with distributed storage and live peers remains independent acceptance work.

## Evidence and compatibility gate

CDR-001 source readback 2026-12-23: [#260](https://github.com/AIFreedomTrustFederation/AIFT-OS/pull/260), exact head f6f35ba04ad29e3ac0945d032da24ddbbc9b7863, [Native Qrypt acceptance 51117339757](https://github.com/AIFreedomTrustFederation/AIFT-OS/actions/runs/51117339757) ran Go 1.27.5 and OpenSSL 3.5.5, with all 16 top-level tests passing and no skips, plus Go vet. This is prior candidate evidence, not proof of protected integration or current production operation.

The stacked [#265](https://github.com/AIFreedomTrustFederation/AIFT-OS/pull/265) candidate at fe315a2211e8dbef5187b5cc0a33353fbe047b1d routes ML-DSA operations through Go crypto/mldsa and x509; SLH-DSA still calls OpenSSL. [Native acceptance 51264628382](https://github.com/AIFreedomTrustFederation/AIFT-OS/actions/runs/51264628382/job/158354652067) failed: Go x509 rejected an OpenSSL ML-DSA PKCS#8 form containing both seed and expanded key. Four root tests failed in archive restoration, signed objects, PQ signatures and sovereign vault; both ML-DSA levels are affected. Do not represent the native migration as accepted, regenerate or silently abandon existing keys, lower checks, or erase prior acceptance evidence. Fix compatibility within this existing candidate and independently verify both key-generation directions, malformed and wrong-suite negatives, persisted-vault/archive restore, race tests and vet. Production signing key custody remains separate and requires explicit authorization.

The existing acceptance job selects the exact PR head; within this module it runs `GOPROXY=off GOTOOLCHAIN=local go test -count=1 -race -v ./...` and `go vet ./...`. Match the actual Go version declared in go.mod and record OpenSSL version, tested revision and results. Do not report a skipped or failed gate as passed. No Go runtime or source behavior changed in this documentation reconciliation.
