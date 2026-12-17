# AIFT Federation Scheduler

The Federation Scheduler classifies every discovered repository without pretending unavailable tooling is failure.

## States

- ACTIVE: verified and runnable here
- PLANNED: valid but waiting for optional runtime or dependency
- WAITING: prerequisite or capability not available
- BLOCKED: real source/configuration problem
- UNSUPPORTED: no provider can handle this repository yet

Missing local tools are not fatal.
Unsupported runtimes are not fatal.
Only real defects are blocked.

## Proposed integration: Holographic Fractal Scheduler

Evolve this discovery/classification implementation alongside the existing planning-only scheduler and durable Federation Automation worker. One shared engine serves local, module, federation, cognitive and continuity scopes. The execution and governance design is documented in the [native scheduler package](native-federation-scheduler/README.md), including its [technical specification](native-federation-scheduler/TECHNICAL-SPECIFICATION.md), [machine-readable contract](native-federation-scheduler/contract.json) and [engineering execution prompt](native-federation-scheduler/ENGINEERING-DIRECTIVE.md). Implementation and independently verified commissioning are separate future gates.
