# AIFT-OS — The Truthful Federation Control Plane

**The operating-system layer of the AI Freedom Trust Federation: federation control plane, discovery, runtime registry, intelligence, dashboards, scheduling, evidence, and orchestration.**

| Federation metadata | Value |
| --- | --- |
| Layer | `operating-system` |
| Role | federation control plane, runtime, registry, intelligence, dashboards, and orchestration |
| Primary implementation | Go with supporting shell/runtime tooling |
| Core principle | truth before automation |
| Relationship to repositories | discovers and coordinates sovereign repositories; does not assume or absorb them |

AIFT-OS exists because federation-wide automation becomes dangerous when the control plane begins with assumptions. Before it schedules, patches, reports, or coordinates anything, it must discover what actually exists: which repositories are present, what metadata they declare, which runtimes and commands are available, what state is verified, what is blocked, and what evidence supports the decision.

The constitutional reason for that design comes from the [One Eternal Scroll of ALO'ha](https://aifreedomtrustfederation.github.io/AI-Freedom-Trust/docs/pdf/one-eternal-scroll-of-aloha.pdf). Its operational discipline is [SOP-ALOHA-001](https://github.com/AIFreedomTrustFederation/AI-Freedom-Trust/blob/main/SOP-ALOHA-001.md).

---

## Sovereign Living Cloud roadmap

The [FractalHub sovereign cloud and naming roadmap](docs/FRACTAL-SOVEREIGN-CLOUD.md) defines the planned convergence of distributed file sharing, private networking, virtual servers, compute, native naming and web hosting. AIFT-OS coordinates these capabilities through existing authority boundaries; the roadmap is not a claim of operational readiness.

## Book I — Truth Before Automation

AIFT-OS treats truthfulness as an operating-system feature. A capability that is planned is not reported as ready. A repository that cannot be found is not invented. A failed command does not become a green status because the desired state was obvious. The operating system begins with evidence and builds its runtime model from that evidence.

This is the technical expression of ALO'ha inside the control plane: relationship begins by seeing what is actually present. A sovereign repository is not merely a row in a central database. It has its own Git history, metadata, commands, dependencies, maintainers, risks, and purpose. The OS may coordinate that repository because it can inspect and name those facts, not because it has erased the repository into a generic federation object.

### Illuminated passage — the circuit of discovery and return

![Harmonic Krystal Torus](https://raw.githubusercontent.com/AIFreedomTrustFederation/AI-Freedom-Trust/main/docs/images/aetherion/harmonic-krystal-torus.png)

For AIFT-OS the torus is an execution diagram: observation moves inward to a runtime model; planning moves outward toward action; verification closes the circuit; reporting returns the result to human authority. The control plane is incomplete if the loop does not return.

---

## Book II — What the Operating System Owns

The operating system owns **federation awareness and orchestration**, not the domain logic of every project. Its architecture is built around discovery, registry, intelligence, readiness, scheduling, execution, evidence, graphing, and reports.

A typical path is:

```text
Federation
  ↓
Discovery
  ↓
Repository and capability registries
  ↓
Runtime intelligence
  ↓
Readiness model
  ↓
Scheduler / plan
  ↓
Approved execution
  ↓
Verification and evidence
  ↓
Report and return
```

Its integration boundaries follow the current repository metadata:

- **AIFT-Genesis → OS:** Genesis defines trust identity, constitutional genome, schemas, and inheritance patterns. The OS discovers instantiated systems; it does not invent their identity.
- **AIFT-Forge → OS:** Forge provides reusable coordination, package, build, and agent patterns. The OS determines which patterns are actually present and executable in a repository.
- **AIFT-Runtime ↔ OS:** Runtime supplies local execution, intelligence, registry, graph, status, pull/push, doctor, and verification behavior. AIFT-OS is the higher control plane that can reason across repositories.
- **VPS ↔ OS:** VPS owns nodes, deployment, relay, and server infrastructure. AIFT-OS can discover infrastructure state and schedule governed work without becoming the infrastructure provider itself.
- **Aetherion ↔ OS:** the economy layer may expose governed capabilities to the OS, but wallet, custody, transaction, and value authority remain in Aetherion and the human consent model.
- **BookSmith / TheMindofAll / portals ↔ OS:** each declares its own federation role and commands. The OS coordinates only what metadata and evidence make available.

`aift.repo.json` is therefore not decoration. It is part of the discovery grammar through which a repository tells the control plane what it is before the control plane decides what may be done with it.

---

## Book III — SOP-ALOHA-001 in AIFT-OS

The shared loop becomes a concrete operating-system lifecycle:

```text
Receive → Inspect → Name → Propose → Consent → Act → Verify → Record → Return
```

**Receive** accepts a repository, command, mission, event, or desired state. **Inspect** runs discovery rather than assumption. **Name** classifies repositories, capabilities, runtimes, dependencies, status, risk, and readiness. **Propose** builds a plan and assigns an explicit next action. **Consent** gates work that exceeds delegated authority or touches high-risk domains. **Act** invokes the real repository or runtime command rather than a simulated success. **Verify** checks the resulting state and architectural invariants. **Record** preserves evidence, reports, registry state, and learning. **Return** reports what happened, what remains blocked, and who owns the next step.

The current Go CLI exposes a smaller **implemented** command set than the full architecture envisions. From the repository root, after building `./aift` as shown below, use:

```bash
./aift help             # list actual commands and readiness labels
./aift status           # local status (doctor is an alias)
./aift apps list        # discover app manifests
./aift registry         # inspect the command registry
./aift bootstrap        # inspect local bootstrap discovery
./aift verify           # local bootstrap checks, not full make verify
make verify             # broader repository verification
go run ./tools/architecture --ci
```

**CLI status and verification scope:** `./aift status` and `./aift verify` run bootstrap checks relative to the **invoking working directory**: expected paths, `git`/`go` availability, and `go build ./cmd/aift`. They do not run `git status`, authenticate the repository or commit identity, check remote CI, or prove operational inference. Missing expected paths are marked `planned`, which yields aggregate `partial` unless another check fails; `./aift verify` exits zero for both `pass` and `partial` and fails only for `fail`. A zero exit therefore does not establish a clean, correctly identified, or fully verified Federation checkout. See [`cmd/aift/main.go`](cmd/aift/main.go).

**Not yet exposed by this CLI:** `aift introspect scan`, `aift capabilities scan`, and `aift runtime scan`. They describe intended control-plane capabilities, not commands implemented in `cmd/aift/main.go`. The `federation`, `repo`, and `workflow` command groups are registered as **planned** and should not be treated as operational. For supported commands and their current status, inspect `./aift registry`.

**Runtime-readiness guide command boundary:** The [runtime-readiness guide](docs/RUNTIME-READINESS.md) currently presents `aift runtime scan/status/ready/blocked/report` and `aift operator check` as operator commands. At this revision, [`cmd/aift/main.go`](cmd/aift/main.go) registers neither `runtime` nor `operator`, so those examples are architectural guidance, not invocable commands in the built `./aift` CLI. Use `./aift help` or `./aift registry` for the implemented command surface and `make verify` for the repository verification gate. The guide's readiness descriptions do not establish that a CLI scan executed or that a discovered service is operational.

### App registry discovery is not application launch

`./aift apps list` discovers app manifests from `registry/apps/*.json`, `.aift/apps/*.json`, and sibling repositories' `.aift/apps/*.json` directories relative to the current checkout. `./aift apps inspect <id>` reports a matching manifest; duplicate IDs are flagged rather than silently resolved. These commands inspect declarations, not running processes or verified integrations.

`./aift apps launch <id> --plan` is **plan-only**: for a uniquely identified app it returns `status: "planned"`, `active: false`, and `verification: "planned"`. It does not execute the manifest's `command` or start an application. In particular, the `status: "ready"` field in [`registry/apps/mobox-uxi.json`](registry/apps/mobox-uxi.json) is manifest metadata, not proof that the Federation Console is listening or that model inference works. Start `bin/aiftd` separately and check `/health` as described below. The distinction is enforced by [`cmd/aift/main.go`](cmd/aift/main.go) and covered by [`cmd/aift/main_test.go`](cmd/aift/main_test.go).

Installation follows the Go implementation:

```bash
git clone https://github.com/AIFreedomTrustFederation/AIFT-OS
cd AIFT-OS
go mod download
go build -o ./aift ./cmd/aift
./aift doctor
```

The optional `aift-os.sh` launcher resolves its checkout from the script location by default, supports `AIFT_ROOT` and `AIFT_OS_HOME` overrides (the latter takes precedence), and builds **`bin/aift` from `./cmd/aift`** on first use. It reuses that CLI executable on subsequent runs and does not detect source changes automatically. After updating CLI source, rebuild it explicitly:

```bash
mkdir -p bin
go build -o bin/aift ./cmd/aift
```

Alternatively, `make build` builds both commands into distinct paths: **`bin/aift` is the CLI**, while **`bin/aiftd` is the separate loopback MoBox UXI HTTP server**. The launcher never executes `bin/aiftd`, even when it exists.

To start the separately built MoBox UXI server from the repository root, use one terminal:

```bash
make build
./bin/aiftd -addr 127.0.0.1:8787
```

In another terminal, check `curl -fsS http://127.0.0.1:8787/health`, then open `http://127.0.0.1:8787` in a local browser. The health response confirms only that the HTTP handler is responding; it does **not** verify model inference, federation discovery, or production readiness. `AIFT_ROOT` selects the federation workspace, `AIFT_UXI_HOME` selects the local persistent state directory, and `AIFT_MODEL_URL` / `AIFT_MODEL_NAME` configure the local inference endpoint and model. If the model endpoint is unavailable, conversational inference reports degraded mode. See the [MoBox UXI operator guide](docs/MOBOX-UXI.md) for UI and configuration details.


### MoBox UXI HTTP exposure boundary

The separate `bin/aiftd` service defaults to `127.0.0.1:8787` and exposes local federation metadata, sessions, artifacts, and registered read-only adapter invocation. The production daemon rejects mismatched Host ports, non-loopback hosts and cross-origin browser requests. Set a unique high-entropy `AIFT_UXI_TOKEN` in the protected service environment to require owner authentication for every route except GET/HEAD `/health`: browser sign-in uses username `owner` and the token as password; automation uses `Authorization: Bearer <token>`. Keep the listener on loopback, do not proxy it publicly, and never log or commit the token. Existing clients must supply credentials when enabled. Without the token the daemon intentionally retains trusted-local compatibility mode; this is not individual authentication. The shared owner credential does not prove a particular person's approval. The `requireLoopback` startup check rejects wildcard and empty-host listen addresses (including `:8787`, `0.0.0.0:8787`, and `[::]:8787`) before the server starts. Use an explicit loopback address such as `127.0.0.1:8787` or `[::1]:8787`, and restrict access to trusted local processes. Run `go test ./cmd/aiftd -run TestRequireLoopback -count=1` to verify this boundary. Action decisions are recorded separately from invocation; the adapter executor rejects mutating adapters, but this does not make the HTTP API safe for network exposure. See [`cmd/aiftd/main.go`](cmd/aiftd/main.go) and [`internal/uxihttp/server.go`](internal/uxihttp/server.go). Loopback binding limits network exposure but is not per-user authentication; trusted local processes can still call the API.

**MoBox UXI operator-guide drift:** The [operator guide](docs/MOBOX-UXI.md) still says no action-invocation endpoint exists, but [`internal/uxihttp/server.go`](internal/uxihttp/server.go) registers `POST /v1/sessions/{id}/actions/{actionID}/invoke`. Its [`Engine.InvokeAction`](internal/uxi/execution.go) path permits only registered non-mutating adapters and requires a recorded approval when an action is marked `approval_required`. This is not a shell, deployment, or wallet execution API; the loopback service supports optional shared-owner authentication, not individual caller identity. Treat the guide's endpoint list and no-invocation statement as outdated until reconciled with source. The route's presence is not evidence of external governance authorization or production readiness.
 The isolated launcher regression test checks this separation, first-run CLI creation, binary reuse, and environment overrides. That mock-based test does not replace a real Go build or full repository verification.

The build creates a local `./aift` executable; it does **not** automatically add `aift` to your shell's `PATH`. For the `aift ...` commands shown above, either invoke `./aift ...` from the repository root or install the executable in a directory on your `PATH`. Run `./aift --help` to inspect supported commands for the checked-out revision before assuming every documented subcommand is available.

### Living Federation world snapshot (read-only)

The separately started Federation Console (`bin/aiftd`) serves `GET /v1/federation/world-snapshot`, an `aift.world.v1` projection of **locally discovered Git worktrees** beneath `AIFT_ROOT`. It includes repository and declared-capability entities, containment relationships, signed 64-bit logical coordinates encoded as decimal strings, semantic visualization hints, evidence references, and a SHA-256 content hash for the root chunk. It does not poll GitHub, verify a live deployment, or establish that a declared capability can execute. See the [HTTP handler](internal/uxihttp/server.go), [snapshot builder](internal/uxi/world_protocol.go), and [local repository discovery](internal/uxi/repository.go).

**World-snapshot readiness aggregation boundary:** Repository-level `status` is calculated from the **declared** statuses in each local `.aift/capabilities.json`, not from executed verification. A `blocked`, `broken`, `fail`, or `failed` capability makes its repository `blocked`; otherwise any `ready`, `active`, or `v1` capability makes it `ready` even if other capabilities remain `planned` or `detected`. Without such a ready declaration, the repository remains `detected`. The world snapshot reuses this aggregate status and its visual palette; a `ready` repository is not proof that every capability is tested, integrated, operational, or authorized. See [`aggregateCapabilityStatus`](internal/uxi/repository.go) and [`repositoryPalette`](internal/uxi/world_protocol.go).

**World-snapshot capability evidence boundary:** The current snapshot builder emits each capability entity with its declared `status` but an empty `evidence_refs` array. Repository entities instead reference local discovery records, including observations of `.aift/capabilities.json`; those records establish that declarations were observed, not that individual capabilities passed tests, performed inference, were deployed, or received authorization. The root chunk hash covers the projected entities and relations, not independently authenticated execution evidence. Consumers must not treat a capability's `ready` or `active` label, or a matching chunk hash, as operational proof. See [`BuildWorldSnapshot`](internal/uxi/world_protocol.go) and [`inspectRepository`](internal/uxi/repository.go).

With the local server running, inspect the response:

```bash
curl -fsS http://127.0.0.1:8787/v1/federation/world-snapshot
go test ./internal/uxi ./internal/uxihttp -run 'TestWorldSnapshot' -count=1
```

The response declares `mutation_mode: "proposal-only"` and `human_consent_required: true`; these are **governance metadata**, not proof of authorization enforcement by an external client. The HTTP service remains loopback-only, with optional shared-owner authentication as described above. Snapshot revisions are deterministic for **identical input evidence**, but local discovery assigns fresh `observed_at` timestamps. Therefore two requests may have different evidence digests, chunk hashes, or revisions without a source-file change. Do not treat a revision as a stable release version, CI result, or cross-repository integration test. The [snapshot tests](internal/uxi/world_protocol_test.go) cover deterministic projection for fixed inputs and revision changes when evidence changes.

### Shell syntax verification and Termux PRoot boundary

The [verification orchestrator](scripts/dev.sh) checks maintained `.sh` files with `bash -n` using `find -exec` rather than Bash process substitution. This avoids dependence on `/dev/fd` during shell-file enumeration on Termux `proot-distro` Ubuntu and makes directory-traversal failures fail the check instead of silently passing. The check handles filenames containing spaces and excludes `.git/` and `node_modules/`.

Run `bash scripts/dev.sh shell` for this focused check, and `bash tests/test-dev-shell.sh` for regression coverage of malformed scripts and a failing `find`. These tests establish shell syntax and traversal error handling, not the success of Go builds or the full `make verify` workflow. The hosted [CI workflow](.github/workflows/ci.yml) uses Ubuntu 24.04 runners; Android PRoot compatibility still depends on the locally installed Bash, find, Go, and filesystem environment.

### Workspace verification and CI prerequisites

This repository also contains a **pnpm-managed JavaScript/TypeScript workspace**, in addition to its Go implementation. The root [`package.json`](package.json) declares `pnpm@11.25.0`, rejects non-pnpm installs in its `preinstall` script, and defines `typecheck`, `lint`, `test`, and `build` scripts. Do not substitute `npm install` for the documented pnpm workflow.

**Installer guard:** The `preinstall` hook checks the package manager *before* removing alternate lockfiles. Rejected npm/Yarn attempts preserve any existing `package-lock.json` and `yarn.lock`; accepted pnpm installs retain the existing cleanup behavior. Verify this with `node --test scripts/preinstall.test.mjs`. CI runs the same regression independently of lifecycle scripts (its dependency installation uses `--ignore-scripts`).

The [CI workflow](.github/workflows/ci.yml) runs on pushes to `main`, pull requests, and manual dispatch. It uses Go from `go.mod` and Node.js 24, installs dependencies with `pnpm install --frozen-lockfile --ignore-scripts`, then runs workspace typechecking followed by the canonical `make verify` target. A local reproduction of its principal checks, with Go, Node.js 24, Corepack, and the pinned pnpm version available, is:

```bash
corepack enable
pnpm install --frozen-lockfile --ignore-scripts
pnpm run typecheck
make verify
```

`corepack enable` makes the `pnpm` executable available to package scripts that invoke `pnpm` directly. If the default shim directory is not writable, use the CI approach: `mkdir -p "$HOME/.local/bin" && corepack enable --install-directory "$HOME/.local/bin" && export PATH="$HOME/.local/bin:$PATH"` before running `pnpm`. Simply prefixing the top-level commands with `corepack` is not sufficient when nested scripts call `pnpm`.

The CLI launcher also has an SDK-free, isolated regression test that checks first-run creation of `bin/` and reuse of the built executable. Run it directly with:

```bash
bash -n aift-os.sh tests/test-aift-launcher.sh
bash tests/test-aift-launcher.sh
```

`make verify-fast` and `make verify` invoke this test through `scripts/dev.sh`. This test uses a mock `go` executable; it does not replace a real `go build` or full CI run.

CI also checks for unexpected working-tree changes and uploads coverage and architecture reports when available. **The existence of this workflow does not mean the current branch has passed CI**: consult the relevant run's actual job results and artifacts before claiming a verified build. The commands above reproduce the main verification steps, not every CI environment or checkout-cleanliness check.

### Federation push sweep failure reporting

The optional `sh push-all-aift-repos.sh` helper **mutates every immediate Git worktree** beneath `AIFT_ROOT` (default `$HOME/AIFT`): it stages all nonignored files, commits changes, rebases from each repository's `origin` branch, and pushes that branch. Inspect every worktree for secrets and unintended changes **before** using it; this is not a read-only audit, a preflight test, or a substitute for each repository's CI.

The sweep continues to other repositories after a pull/rebase or push failure, but it now reports `FAIL` and returns a nonzero exit status if any such synchronization fails. A failed pull/rebase **skips the push for that repository**. Successful synchronization prints `DONE.` only when no such failures were detected. Worktrees without an `origin` are skipped, not counted as successfully synchronized. The helper does not roll back local commits, resolve conflicts, inspect branch protection, verify builds, or guarantee that every repository was pushed.

To reproduce the successful-push, failed-pull, and failed-push cases using disposable local Git repositories and injected failures (no production remotes), run:

```bash
bash tests/test-push-all-aift-repos.sh
```

### Commit-bound Federation evidence assessment (offline)

The [Federation evidence consumer](scripts/check_federation_evidence.py) accepts supplied `aift.verification.v1` JSON records using repeatable `--expect AIFreedomTrustFederation/REPO=COMMIT_SHA` and `--input RECORD.json` arguments. It checks repository identity and exact expected commit, record structure, unique checks and repositories, consistent check exit codes, and explicit security, dependency, and deployment gate statuses. It emits an `aift.federation-assessment.v1` JSON report; missing, stale, contradictory, or failed evidence produces a nonzero exit. An assessment of `partial` means reported checks passed but one or more gates remain unverified or not applicable. The consumer's `reported_pass` status reflects consistency of **supplied** records, not independently authenticated execution.

This is a **read-only, offline structural validator**. It does not fetch GitHub artifacts, authenticate their origin or run conclusion, verify signatures, establish that supplied SHAs are current default-branch heads, test live integrations, or authorize deployment. Supply expected commits and records from a separately trusted source. The [consumer regressions](tests/test_federation_evidence.py) run within `make verify-fast` and `make verify`; reproduce that focused test with:

```bash
python3 -B -m unittest discover -s tests -p test_federation_evidence.py -v
```

### Cross-repository verification

For a best-effort check of the local AIFT workspace, run:

```bash
bash scripts/verify-all.sh "$HOME/AIFT"
```

This helper inspects Git worktrees immediately under the selected workspace and attempts available npm lint/typecheck/test/build, Cargo check, and Go tests. It continues across repositories but now returns a **nonzero exit status** if an attempted check fails, a required tool for a detected manifest is missing, or no Git repositories are found. A green result is not proof that every repository has tests: npm commands use `--if-present`, so absent scripts are skipped; other languages and nested worktrees are outside this helper's coverage. Use each repository's own documented verification command and inspect CI results before declaring a federation-wide release verified.

The truthfulness contract remains strict: no invented commands, fabricated repositories, silent failures, fake readiness, or capability claims unsupported by evidence. A planned object may be reported as planned. A missing object must remain missing. A blocked object remains blocked until the evidence changes.

---

## Book IV — A Federation That Can See Itself

AIFT-OS becomes useful when the Federation grows beyond what any person can reliably hold in working memory. The operating system maps repositories without making them dependent on hard-coded names. It gives the human operator a graph of what exists, a readiness model of what can act, and an evidence trail for why an action was proposed or performed.

That makes the OS a constitutional mechanism as much as a technical one. Sovereignty without discovery becomes isolation. Coordination without sovereignty becomes centralization. AIFT-OS is designed for the middle condition: repositories remain themselves, while the Federation becomes capable of knowing how they relate.

### The Return of the Word

In AIFT-OS, the Word returns as verified state. A request becomes inspection, inspection becomes a named model, the model becomes an approved plan, the plan becomes action, and action returns as evidence rather than assertion. The operating system speaks truthfully because it has learned to return what it can prove.

## Engineering upgrade preparation

See the [staged upgrade plan](docs/UPGRADE-PREPARATION.md) for the reviewed
baseline, repository-specific verification gates, integration sequence and
acceptance criteria. This plan does not certify current readiness.

The [engineering command contract](docs/COMMAND-CONTRACT.md) records prerequisites, side effects, failure meanings and verification limits.

See the [real producer integration guide](docs/PRODUCER-INTEGRATION.md) for the
pinned Runtime/Forge source-QA test, offline consumption and retained evidence
limitations.


---

## Universal OS and Embodied Frontier Architecture (proposed)

AIFT-OS is **already a federation control-plane codebase**, but the longer-term project also targets a native Linux-based operating system, a secure hosted OS session, a Living Universe desktop, a reversible pre-boot manager for explicitly supported hardware, and future local-first phone/robot integrations. **These additions are architectural and engineering milestones, not deployed capabilities.** The current Go federation kernel is not a hardware OS kernel; a Windows-compatible PC UEFI boot manager is not a replacement BIOS; Apple Silicon requires its own supported boot chain; a robotics simulator is not a safety-certified physical device.

Explore the proposed architecture and source-editable diagrams:

- [Universal platform overview and infographic](docs/platform/README.md)
- [Windows/Intel Mac/Apple Silicon/ARM boot compatibility and infographic](docs/platform/boot-and-device-compatibility.md)
- [Future AI phones, robots, wearables and independent safety](docs/platform/embodied-frontier-os.md)
- [Operating desktop, app manifest and versioned service contracts](docs/platform/desktop-and-service-contracts.md)
- [Recursive Fibonacci intelligence, context, persistent memory and training curriculum (proposed)](docs/platform/fibonacci-intelligence-memory-training.md)
- [Evidence-gated milestones, safety and release handoffs](docs/platform/verification-and-release.md)

These guides leave repository and constitutional authority unchanged, distinguish simulated, proposed and verified features, and prohibit unattended physical firmware, disk, boot-security or robotic-actuator changes. Real status comes from linked exact-head tests and approved release artifacts, not roadmap labels.

## Federation-wide continuity and development policy

The [Federation Prime Directive](FEDERATION-PRIME-DIRECTIVE.md) prioritizes perpetual continuity, integrity, sovereignty, and recoverability. Current architecture, workflows, capabilities, and deployment descriptions are provisional development-stage decisions, not permanent limitations. Do not claim unverified capabilities are operational.

Prefer direct commits to the configured default branch for reversible, low-risk work when protections permit. Where PRs are required, merge only after exact-head checks, required reviews, mergeability, and recovery gates pass. Eligible low-risk PRs may auto-merge. A default-branch commit is not authorization for production deployment or destructive changes. Use the existing AIFT Federation Automation GitHub App as the preferred shared automation identity.
