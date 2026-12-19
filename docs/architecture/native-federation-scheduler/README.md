# Native Federation Scheduler — plain-language vision

**Status: proposed; source reconciliation and production acceptance remain required.**

The Federation already has software that discovers repositories, plans work and runs certain jobs. Our goal is to connect those existing pieces so the Federation can initiate its own work, remember what it has done, recover after interruptions and verify outcomes independently. We are not starting a second scheduler, an independent identity issuer, a second Living Genome or a competing queue.

Every sovereign node can inherit the same scheduling framework from the Living Genome. A node can run local services, participate in authorized Federation work and contribute evidence. The shared Living Genome is replicated knowledge and contracts, not a mandatory central server. Each protected resource still needs a valid current authority: two devices must never both gain permission to change the same resource merely because each sees a scheduled job.

## Five scopes of one engine

- **Local:** a node manages its own processes, resources and health.
- **Module:** a Compose module schedules work within its own permitted responsibilities.
- **Federation:** authorized work is placed on suitable enrolled nodes, without conflicting ownership.
- **Cognitive:** Aetherion provides bounded native inference, research and code assistance.
- **Continuity:** interrupted tasks, backups, evidence and recovery are reconciled.

The five initial profiles are ALIA (observatory), Hermes (independent acceptance), Mysterion (Living Genome), Booksmith (living memory) and Aetherion (research and evolution). Their examples are **disabled** and do not start anything. The profile names identify capabilities, not proof that the corresponding native services are running.

## How a job becomes trustworthy

1. A versioned schedule describes the reason, permitted work, timing or event, required capabilities, limits and result.
2. The scheduler identifies a unique occurrence, records it durably, checks dependencies and admits it to the existing queue.
3. An enrolled capable worker claims it. For protected changes, Monolithic0de grants time-limited authority (maximum ten minutes) tied to the exact resource and revision; worker heartbeats alone grant no authority.
4. A trusted handler executes in an isolated bounded workspace. A model may propose work, but cannot grant itself permissions or mark its own work independently accepted.
5. The worker records evidence and an independent verifier checks it. If execution is interrupted, recover from the durable record and reconcile any uncertain external effect before retrying.
6. The Nervous System communicates verified events and the Living Genome may project their scoped results.

When disconnected, a node can continue eligible local/read-only work. If it cannot establish authoritative permission for a conflicting protected change, it must stop that change. This protects the Federation rather than pretending to guarantee availability and consistency during every network failure.

## Build and migrate in order

First reconcile existing source branches and contracts. Demonstrate persistence and recovery on one node. Then demonstrate safe authenticated three-node coordination, partition behavior, and separate physical-host acceptance on approved Termux and VPS/other nodes. Run the five profiles in shadow mode, compare receipts with existing scheduled tasks, and request explicit cutover approval. Keep the external tasks and a rollback path until their replacements are actually verified.

GitHub and Cloudflare remain optional bridges for activities that specifically depend on them; offline native scheduling must not require either. Native inference must not automatically use a paid or external provider. No new service, credential expansion, production deployment or monetary function is authorized by this document.

The Federation Prime Directive prioritizes continuity and recoverability; no single device, model, provider, or credential should be the last viable recovery path. This is a direction for development, not a promise of flawless autonomy or current operational status.

## Related documents

- [Engineering directive (copy-ready prompt)](ENGINEERING-DIRECTIVE.md)
- [Technical specification](TECHNICAL-SPECIFICATION.md)
- [Machine-readable implementation contract](contract.json)
- [Proposed task schema](task-manifest.schema.json)
- [Disabled initial task profiles](task-profiles.example.json)
- [Existing planning-only scheduler](../../SCHEDULER.md)
