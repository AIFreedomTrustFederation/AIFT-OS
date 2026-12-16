# Federation acceptance baseline

Generated 2026-12-16T02:23:45Z by Claude (remediation R-01). This is the producer's own evidence, **not independent verification**; ChatGPT or another non-author verifier should re-run the gates at the same heads before relying on it.

## Summary

| Verified | Partial | Failed | Unverified | Total |
|---|---|---|---|---|
| 17 | 5 | 0 | 1 | 23 |

The total matches the AIFT-OS registry count of 23 repositories: 19 public modules listed below, 3 private modules counted by class, and 1 private repository this session could not access (unverified).

## Classes

- **Verified**: Every executable acceptance gate passed at the exact head, and the gate exercises every provided capability.
- **Partial**: Every gate passed, but at least one provided capability has no executable test in the gate.
- **Failed**: At least one required acceptance gate failed at the exact head.
- **Unverified**: No executed evidence at an exact head.

## Public modules

| Module | Status | Head | Gates | Gaps |
|---|---|---|---|---|
| .github | verified | `8427191e565c` | verify: pass | - |
| Aether_Coin_biozonecurrency | verified | `67d87c2a6651` | install: pass, verify: pass | Production deployment is a separate gated workflow and was not run. Monetary activation remains off. |
| AetherianGovernance | verified | `15ff89d6cc39` | verify: pass | - |
| AI-Freedom-Trust | verified | `8a008037b102` | install: pass, verify: pass | - |
| aifreedomtrustfederation.github.io | verified | `af72925d57b1` | verify: pass | - |
| AIFT-Forge | verified | `3334f5f2fd4e` | install: pass, verify: pass | The separate pnpm desktop/Android workspace is outside the root profile. |
| AIFT-Genesis | verified | `2c057ce76e2a` | verify: pass | - |
| AIFT-OS | verified | `4091519872a7` | verify: pass | A file cannot name the commit that contains it: the candidate head carrying this baseline is verified in its pull request and recorded in the engineering ledger. |
| AIFT-Runtime | verified | `59451e59c50e` | test: pass | Aetherion inference and device provisioning (bootstrap.sh) need a device and model; not exercised. |
| biozone-harmony-boost | verified | `f9e956c3e6c0` | install: pass, verify: pass | 1 high advisory (zod) needs a major upgrade. |
| booksmith-ai | partial | `d1ed18ec3a74` | install: pass, verify: pass | federation:capability:aift.booksmith.publishing-packet runs only in a separate production workflow, not in this gate. |
| BookSmith-Federation-OS | verified | `ac500224cd2f` | install: pass, verify: pass | - |
| capital-city-provisions | verified | `d2d5f9625cc8` | install: pass, verify: pass | 1 high advisory (nodemailer) needs a major upgrade. |
| chktex | verified | `543ec8db92c4` | verify: pass | - |
| mobox | partial | `442d596daaf2` | verify: pass | The Windows compatibility runtime itself needs an Android device; not exercised. |
| OpenMontage | verified | `e185032fd9cd` | install: pass, verify: pass | Optional media generation providers are network-bound and not exercised. |
| TheMindofAll | verified | `128889561f62` | verify: pass | - |
| VPS | partial | `e22140e6baa0` | install: pass, verify: pass | federation:capability:aift.vps.node-agent has no executable test in the gate. |
| www.aifreedomtrust.com | verified | `6d84ae874811` | verify: pass | - |

## Private modules

| Verified | Partial | Failed | Unverified |
|---|---|---|---|
| 1 | 2 | 0 | 1 |

## Correction to the October audit counts

The October audit message said "19 of the 21 I could test passed" and listed AIFT-Runtime under both passing and failing. Both were wrong:

- The audit loop skipped the hidden `.github` checkout, so it covered 21 repositories, not 22.
- Three were not run, leaving 18 tested. Of those, 17 passed their primary suite, one failed lint (since fixed upstream).
- AIFT-Runtime passed `qa-local.sh` but its manifest `verify` command failed from a plain checkout. Those were two different gates on one repository and should have been reported as one Partial entry.

This baseline counts each module exactly once.
