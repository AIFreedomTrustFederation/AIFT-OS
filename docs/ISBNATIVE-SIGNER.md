# ISBNative publication signer

Status, December 23, 2026: implemented and tested with disposable keys and a disposable Monolithic0de store. Not installed on any host. No real key exists.

## Plain language

Infinitarian Press books get a signed ISBNative receipt that says "this exact file is this edition." The founder decided on December 19, 2026 that this signing authority belongs to the Federation through FIAM and Monolithic0de, under founder stewardship, and that no AI agent may permanently hold the private signing key. On December 23 the founder chose the Hermes host to keep the signer key.

`isbnative-signer` is the small program that runs on that host. It keeps the signer key in a locked folder and signs a receipt only when Monolithic0de has issued a ten-minute lease for that exact file. An agent can ask for a signature; it only ever gets the signed receipt back. The founder's own root key stays offline and is the only key that can appoint, replace or switch off this signer.

ISBNative identifiers are not ISBNs.

## What it does

| Command | Effect |
|---|---|
| `init --key-dir DIR` | Creates the signer key on this host (directory 0700, key file 0600, never overwritten, refused inside a git work tree). Prints only the key id and public key. |
| `show --key-dir DIR` | Prints the key id and public key. |
| `prove --key-dir DIR --proposal FILE` | Adds this key's proof of possession to a `key-register` or `key-rotate` proposal that registers this very key. It signs nothing else. |
| `sign --key-dir DIR --store M0 --principal ID --lease-id ID --fencing N --anchor HEX --artifact-id ID --sha256 HEX --bytes N --location URL [--file PATH] --out FILE` | Asks Monolithic0de `AuthorizeTransaction` for scope `isbnative:<NS>/receipts`, operation `isbnative:sign-receipt`, revision `sha256:<digest>`. Only if allowed, signs an ISBNative receipt v2 that embeds the issuer-signed authorization, and writes a proposal for booksmith-ai `authority.mjs apply`. |

Denied, expired, revoked, stale-fencing or wrong-digest leases sign nothing. With `--file`, bytes that don't match the requested digest are refused before Monolithic0de is asked.

## Technical notes

- Package `internal/isbnativesigner`; CLI `cmd/isbnative-signer`.
- Key id: SHA-256 of the DER SubjectPublicKeyInfo, as in the ISBNative journal.
- Byte formats reproduce booksmith-ai `scripts/isbnative/registry.mjs` exactly (`lifecycleBytes`, `receiptBytesV2`, canonical JSON, JavaScript `JSON.stringify` strings). `testdata/js-vectors.json` holds golden vectors produced by that implementation; the authorization digest is SHA-256 of Go's `encoding/json` encoding of the Monolithic0de `Receipt`, which registry.mjs reproduces.
- Cross-language end to end (local, disposable keys, Dec 23): a root key made with booksmith `keygen.mjs`, this signer's `prove`, booksmith `apply`, a lease from `publishgate setup`, this signer's `sign`, then booksmith `apply --lease-authority` and the independent `verify.mjs`: receipt accepted, artifact admitted, replay refused, tampered file denied.
- Tests: `go test ./internal/isbnativesigner/` (golden vectors, custody guards, proof scope, lease-scoped signing and its denials).

## Commissioning on the Hermes host (not done)

1. Founder, offline: generate the root key with booksmith `scripts/isbnative/keygen.mjs --role root` and publish its fingerprint (the trust anchor).
2. On the Hermes host: `isbnative-signer init --key-dir /var/lib/aift/isbnative-signer` (outside any repository, owned by the service account).
3. In the host's Monolithic0de store: enroll the signing principal (FIAM/FUIP identity) and have the founder grant a standing delegation for `isbnative:INFINITARIAN/receipts` with operation `isbnative:sign-receipt`. Pin the store's issuer public key in booksmith `authority.json` `leaseAuthority.issuerPublicKeys`.
4. Register the signer in the journal: `authority.mjs propose --kind key-register --role owner --authorized-by ROOT`, `isbnative-signer prove`, founder `authority.mjs sign --as authorization` offline, `apply`.
5. Remaining increment: expose `sign` as a Monolithic0de MCP tool so remote, OAuth-authenticated principals can request signatures without shell access to the host.
