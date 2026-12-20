# AIFT Event Bus

The Event Bus is the nervous system of AIFT-OS.

It records meaningful operating-system activity as append-only runtime evidence.

## Principles

- Events are runtime state, not source truth.
- Events should be append-only.
- Events should support replay.
- Events should be generated from observable actions.
- Events should not pretend a capability is active unless validation proves it.

## Commands

- `aiftd event-bus publish <topic> <message> [key=value...]`
- `aiftd event-bus list`
- `aiftd event-bus replay [topic]`
- `aiftd event-bus report`

## Runtime artifacts

- `var/events/event-bus.jsonl`
- `reports/event-bus.md`

These are intentionally ignored generated runtime artifacts.

## Federation Nervous System (v1)

`internal/nervous` is the contract/delivery layer for authorized events:
versioned envelopes, per-source sequence ordering, idempotent retry, bounded
per-subscriber mailboxes, retry/backoff, dead letters, checkpoints and a
sanitized read-only Observatory projection.

It is not a replacement for the diagnostic event bus and does not auto-migrate
producers. The old bus remains a diagnostic append-only log. See
[FEDERATION-NERVOUS-SYSTEM.md](FEDERATION-NERVOUS-SYSTEM.md) for the envelope
contract, delivery semantics, failure matrix and non-claims.

Entry point: `aift nervous <command>` (package `internal/nervous`, CLI command
`nervous`). Executed checks: `go test ./internal/nervous/` and
`bash tests/nervous-smoke.sh`.
