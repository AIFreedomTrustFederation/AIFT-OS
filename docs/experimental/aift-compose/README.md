# AIFT Compose integration contract

Status: experimental, offline only. Not authorized for production activation.

The existing internal/modules registry owns discovery. Scan regenerates .aift/module.json; never store authoritative release pins there. Forge owns immutable release metadata and artifact publication. Runtime and VPS own execution. Compose coordinates desired state without replacing those authorities.

## Permanent regression command

From the repository root, on Linux with Python 3 and cryptography installed (Ed25519 raw public key support required):

```sh
python3 -m unittest discover -s docs/experimental/aift-compose -v
```

The suite must pass before changes to this prototype. Canonical repository verification and exact-head hosted CI remain additional gates. Do not treat this command as evidence of real application activation.

## Release contract

Keep publisher-controlled release manifests separate from generated discovery metadata. The desired state must pin immutable SHA-256 digests and exact dependency digests. A verified release must bind publisher identity, module ID, target platform, version, artifact digest, source commit, provenance and SBOM. The experimental manifest does not yet implement all these fields. Trust roots must be configured independently of downloaded manifests; rotation and revocation are required before production.

## First operational acceptance

Use isolated Booksmith and Aetherion instances. Publish two Booksmith releases through GitHub, verify their provenance, stage only the changed package, activate it through Runtime, verify manuscripts and unchanged Aetherion process/model digest, inject a failed update and demonstrate rollback. Record exact source and artifact digests, health results and applicable Cloudflare verification in GitHub. No production deployment or real user data in this test.

## Integration boundary

Do not register the experimental Python controller as a second production service. Integrate planning with internal/modules and reuse Forge, Runtime, VPS and the existing application registry. No new PRs under V31; main-first changes remain subject to repository verification and protection.

## Native read-only planning (COMPOSE-04.02)

Run `aiftd modules plan --desired desired.json --installed installed.json`. Desired JSON is an object keyed by module ID; each value has a lowercase `sha256:` digest followed by 64 hexadecimal digits and an optional `requires` object mapping dependency IDs to exact digests. Installed JSON maps module IDs to installed digest strings (unmanaged entries are retained even if opaque). Both files are explicit, read-only inputs limited to 4 MiB each. The output is deterministic JSON containing `stage`, `unchanged`, and `unmanaged` arrays. Missing dependencies, incompatible pins, cycles and invalid inputs fail without a plan. No packages are downloaded, activated, removed or trusted by this command. Forge release authenticity, platform/provenance verification and runtime acceptance remain separate gates.
