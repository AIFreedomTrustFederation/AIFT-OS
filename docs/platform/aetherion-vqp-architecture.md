# AETH-VQP-001 — Aetherion Virtual Quantum Processor
Status: proposed architecture and repository commissioning plan, 2026-12-26. Implementation and production acceptance are not established by this document.

Tracking charter: [AIFT-Genesis #26](https://github.com/AIFreedomTrustFederation/AIFT-Genesis/issues/26). Scientific contract remains with AIFT-Genesis. This extends the [Eternal Now quantum execution research](eternal-now-quantum-execution.md), rather than replacing its QNT-001–012 program.

## North star
Build a sovereign quantum research and execution fabric: a portable virtual processor, resource-aware multi-backend compiler, federated execution, reproducible experiment archive and installable Quantum Studio. A classical simulator executes mathematical models of quantum systems; an optional physical QPU adapter submits to actual hardware and reports that capability explicitly. Neither simulation nor metaphor establishes physical coherence, quantum speedup or cryptographic security.

## Repository commissioning
Proposed repository: AIFreedomTrustFederation/Aetherion-VQP, default branch main. Authorized owner creates it after reconciling existing repositories and confirming visibility and license. Start private if visibility has not been selected. Do not overwrite existing files, force push, duplicate existing engines or add a new authority plane. Register the repository through the current Federation registry mechanism as planned/experimental until exact-head evidence exists. Use existing automation identity and applicable review checks.

Initial tree (logical ownership, not a claim that these files exist):
```
README.md
AGENTS.md
docs/{architecture,execution-contract,research-protocol,roadmap,security,reproducibility}.md
docs/adr/0001-native-vqpu.md
cmd/vqp/
pkg/circuit/
pkg/backend/
internal/{statevector,stabilizer,tensor,noise,hamiltonian,fibonacci}/
api/
experiments/
fixtures/
benchmarks/
tests/
```
README explains scope, supported capability and local quickstart; AGENTS defines source reconciliation, exact-head testing and truthful status. Use module boundaries consistent with Forge/Runtime and share code without circular dependencies. License follows owner-approved policy; do not silently relicense imported work.

## Architecture and ownership
- AIFT-Genesis: scientific contract, experiment definitions, mathematics and research priorities; Aetherion-VQP implements the canonical processor interface and reproducibility tooling.
- AIFT-Forge: reusable numerical kernels and compiler primitives; AIFT-Runtime: existing local execution, cancellation and lifecycle adapters.
- AIFT-OS: discovery, capability presentation and job coordination through existing control-plane contracts, not a second simulator or authority store. Monolithic0de: existing scoped authorization and mutation boundary; no research-specific bypass or change to lease semantics.
- VPS: enrolled worker resource discovery, independent batches, bounded distributed contractions and checkpoint recovery; cloud is optional.
- Aetherion-Vision and www.aifreedomtrust.com: Quantum Studio frontend, app manifest, job status, results and evidence using real APIs. Obsidian/Ivory design, metallic twelve-phase validator palette from canonical design sources, accessible color-independent labels. A toroidal phase visualization is a representation unless its topology is actually implemented and tested.
- BookSmith / Living Records: equations, provenance, reproducible publications, negative results. Mysterion coordinates registry and source convergence; Aetherion researches; Hermes independently verifies; ALIA observes service truth. Preserve established FractalHub, Qrypt, CircleUnchain and UI interfaces where available; their availability and exact contract must be checked before integrating.
- ALO’ha: participation and resource donation are voluntary; owners retain control, can revoke access, and are not compelled to accept a religious test. Research adoption proceeds independently of unrelated repository releases.

## Execution contract (proposed v1)
Versioned circuit IR: qubit count, little-endian bit convention (q0 least significant), operations with finite typed parameters, ordered target/control indices, classical registers and measurement semantics. Begin with a small explicit gate set and validate before allocation. OpenQASM 3 compatibility is incremental; unsupported constructs return typed errors, not silent approximations. Backend capability declares simulation method, supported gates, precision, maximum admission estimate and simulation vs physical hardware. Request includes circuit digest, backend preference, shots, seed, noise-model digest, precision, resource/deadline cap and existing scoped authorization reference. Result contains job identifier, terminal status, backend and revision, config/fixture digests, measured wall time, peak memory, shots/counts or observable estimates, numerical/statistical uncertainty and output digest. Sign receipts only via actual existing authority. Job states queued/running/succeeded/failed/cancelled remain distinguishable; retries are idempotent by job identity and input digest. Cancellation propagates to workers. Do not execute arbitrary circuit-supplied code.

## Resource and security model
Dense complex128 statevector lower bound = 16 * 2^n bytes; density matrix = 16 * 4^n bytes. Compute checked bounds before shifts, allocation or worker fan-out, include scratch/serialization overhead and reserve memory; no increase in swap requirement. Bound qubits, shots, gate count, execution time, concurrent jobs and response size. Use existing identity, transport security and admission control. No credentials in experiment payloads, receipts or logs. Untrusted worker results need independent sampling/replay checks; a hash alone is not correctness proof. Checkpoint integrity includes circuit, precision, backend, revision and shard identities. A lost worker cannot turn a failed partial result into success. Browser/Android runs default to conservative budgets; benchmark actual memory instead of assuming device availability. No automatic paid hardware submission or cloud spend.

## Parallel milestones
| Milestone | Evidence for completion |
|---|---|
| V0.0 source convergence | existing code and licensing inventory, repo and registry readback, docs and owner review |
| V0.1 portable kernel | standard-library Go complex128 CPU; H/X/Y/Z/S/T/Rx/Ry/Rz/CX/CZ/SWAP; Bell/GHZ, inverse and seeded measurement fixtures; 12-qubit bounded Termux/Linux demonstration |
| V0.2 execution and tooling | typed circuit IR, CLI, small OpenQASM subset, WASM parity, cancellation, resource rejection and job receipts |
| V0.3 specialized engines | stabilizer for Clifford, MPS/tensor for suitable entanglement, documented truncation and comparison against dense oracle |
| V0.4 research lab | density matrix / trajectory noise, Hamiltonian evolution, Fibonacci word generation, QNT-003 reproduction protocol and negative results |
| V0.5 federation | independent shot/parameter jobs, then contraction task graph, worker loss recovery, measured cost and scaling |
| V0.6 Quantum Studio | actual backend discovery, circuit editing, Bloch sphere, evidence, accessible phase visualization and local execution |
| V0.7 adaptive compilation | cost-aware backend selection, circuit simplification verified by equivalence, AI proposals checked against numerical oracle |
| V1.0 validated service | independent exact-head acceptance, versioned APIs, documented supported capacity, opt-in deployment and rollback |
| V2+ hybrid research | quantum chemistry, error-correcting code experiments, adaptive pulse discovery and optional physical hardware interoperability; claims scoped to evidence |

These are milestones, not global gating dependencies; teams may work concurrently with mock interfaces marked as mock. No production deployment authorized by this plan.

## Research acceptance
Use existing AETH-QNT-001–012 numbering. Fibonacci words W0=B, W1=A, Wn=W(n-1)W(n-2); explicitly specify order of application. Phase torus with omega2/omega1=phi is a synthetic phase manifold, not extra physical time. Compare periodic, randomized and standard decoupling with matched time, operation/energy budgets, noise and initial conditions. Report edge and bulk observables separately. Reproduce the published ten-ion model from paper and supplement, not a target number alone. Sources: [Dumitrescu et al. 2022](https://doi.org/10.1038/s41586-022-04853-4), [Else et al.](https://doi.org/10.1103/PhysRevX.10.021032), [OpenQASM specification](https://openqasm.com/). Preserve raw configurations, seeds, units, uncertainty and failed trials. Aetherion-generated hypotheses do not constitute results.

For noiseless small fixtures check normalization error <=1e-10, analytic amplitudes up to global phase, inverse identities, qubit ordering, and independent dense-reference parity; for sampling check distributions against predeclared statistical intervals rather than exact equality across different RNGs. Include invalid gates/indices, NaN parameters, overflow, cancellation, resource caps, backend fallback truthfulness, checkpoint corruption and duplicate submission tests. Run architecture-specific benchmarks with exact source revision, build flags, machine, resource budgets and logs; use independent Hermes reproduction before acceptance. Report supported qubits together with circuit family, method, precision and memory; do not compare stabilizer capacity directly with generic statevector capacity.

## Source anchors
- [AIFT-OS existing research at observed revision](https://github.com/AIFreedomTrustFederation/AIFT-OS/blob/8264b435560579c85a1b84f34d8614ee93270211/docs/platform/eternal-now-quantum-execution.md)
- [VPS distributed research](https://github.com/AIFreedomTrustFederation/VPS/blob/74060540ee8813d4fe56dc393b190ec1101b7116/docs/eternal-now-quantum-vps.md)
- [BookSmith research manuscript](https://github.com/AIFreedomTrustFederation/booksmith-ai/blob/c5a0c730dd92d6157bd10a60c694ea398cc95206/books/fhqcm/math/eternal-now-quantum-research.md)

First next action: authorized owner commissions repository; reconcile the registry and implement V0.1 with existing primitives. Do not mark it created or operational until verified.