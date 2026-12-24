# QNET-001 — Federation Quantum Network and Distributed Quantum Computing

Commissioning issue: [AIFT-OS #258](https://github.com/AIFreedomTrustFederation/AIFT-OS/issues/258).

## Goal and scientific boundary

Evolve the existing Federation into a modular quantum computing network capable of building verified entanglement links between physical quantum endpoints, allocating those links to distributed computation and recording independently inspectable experiment provenance. Ordinary Android, VPS, and other computers remain first-class classical coordinators, simulators and evidence hosts. They do not become physical qubits by connecting over the Internet, performing post-quantum cryptography, or sharing correlated classical records. Biozoe's existing temporal-entanglement terminology denotes cryptographic/time binding; do not relabel it as physical quantum evidence.

Physical entanglement is a finite, fragile resource. Create link-level Bell pairs when required, herald successes, track availability/quality/expiry, consume resources during operations and regenerate as needed. An evolving fractal or recursive topology can guide policy and visualization but is not evidence for quantum behavior. Entanglement does not communicate messages faster than light. Quantum teleportation necessarily requires a classical channel; unknown quantum states cannot be copied into ordinary FractalHub files.

## Native integration

- AIFT-OS: node capability discovery, a future quantum-specific resource scheduler adapter, experiment state, routing and backend control. Existing Federation Scheduler remains authoritative.
- Monolithic0de: mandatory 600-second native leases, fencing, exact revision and atomic authorization for classical control mutations. Pair lifetimes and quantum hardware reservations have their own shorter measured expiration, and cannot be extended merely by renewing a classical lease.
- AIFT-Qrypt: protect classical traffic, identity bindings, signed provenance, circuit descriptions and receipts. PQ cryptography is distinct from producing entangled states.
- FractalHub: encrypted retention of permitted classical circuit inputs, calibration, outcomes, source and reproducibility metadata; never claim to store copies of unknown qubits.
- CircleUnchain: append-only commissioning history and explicitly separated simulation/hardware evidence; public projections contain only reviewed redacted fields. No automatic monetary issuance.
- Hardware adapter: vendor-neutral enrollment of lab or hardware providers only after authenticated independent verification. External hardware use, procurement or spending requires separate approval. No hosted backend dependency or hardware activation included in this change.

## Staged research program

| Gate | Experiment | Required evidence |
|---|---|---|
| Q0 | Four-qubit reference simulation | All four Bell outcomes with correct classical Pauli corrections, probabilities, ideal fidelity and CHSH expectation, separable negative control |
| Q1 | Multiple existing classical nodes | Backend contract, authenticated scheduler, pair reservation/expiry/consumption and replay/fencing tests; simulation remains labeled |
| Q2 | Two physical quantum network endpoints | Independent identities, physical quantum link, heralding, calibration, raw measurement evidence, fidelity/uncertainty or suitable entanglement witness |
| Q3 | Three-site entanglement swapping | Independent relay and end-node data, measured end-to-end fidelity/witness, loss, latency, rates and repeatability |
| Q4 | Distributed quantum circuit | Remote operation or teleportation-based gate with measured output fidelity/error and reproducible comparison against appropriate baselines |
| Q5 | Modular network scaling | Verified link graph, resource-aware routing, quantum repeaters where necessary, measured reliability, security and operational acceptance |

No physical hardware or entangled links have been independently observed. Q0 is only a deterministic reference calculation: the ideal model predicts fidelity 1 and CHSH expectation 2√2 for a corrected Bell pair, not observed experimental measurements. Quantum hardware evidence must include raw data, sample counts, measurement settings, hardware/firmware IDs, calibration, timing, loss/detection handling, uncertainty, and independent review. A hardware CHSH experiment requires careful statistical and experimental assumptions; simulated values cannot substitute for it.

### Reproduce the seed

```bash
go test ./internal/quantumnet ./cmd/aift-quantum-sim
go run ./cmd/aift-quantum-sim
```

The new command outputs machine-readable simulation data, never physical claims, a commissioned service, or an issuance receipt. This package is not wired into the active scheduler, Monolithic0de, FractalHub, explorer deployment or production network. Retain exact source hashes and stage independent acceptance before those integrations. Do not bypass the active HFS16.4 checkpoint recovery work.

## Primary references

- IRTF RFC 9340, *Architectural Principles for a Quantum Internet*: https://datatracker.ietf.org/doc/html/rfc9340
- NIST, *Quantum Networks at NIST*: https://www.nist.gov/pml/quantum-networks-nist
- NIST, *Connecting Quantum Network Nodes*: https://www.nist.gov/pml/productsservices/quantum-networks-nist/connecting-quantum-network-nodes
- U.S. DOE, *Quantum Networks*: https://www.energy.gov/science/doe-explainsquantum-networks
