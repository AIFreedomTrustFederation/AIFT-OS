# Fibonacci memory first retrieval slice

Extends the canonical [aift.memory.fibonacci.v1](fibonacci-intelligence-memory-training.md) contract. This implementation is a bounded, deterministic local session recall command, not a complete token-budget planner, embedding index, summary tree or training engine.

Use `/recall search words` within an existing authorized UXI session. The existing durable session store remains the only source of truth. Results contain exact excerpts and source turn IDs, grouped by Fibonacci age band, ranked by distinct matched terms and recency (not trust). Search scans at most 4096 recent turns, up to the first 8192 Unicode code points of each eligible turn, and displays at most five excerpts of 256 code points each. Omitted scan ranges and long-turn limits are disclosed. Prior recall commands and generated recall transcripts are excluded. The user can still inspect original session history. No cross-session access, new database, model call, training, network or automatic insertion of historical instructions into a model prompt.

Tests exercise a 100-turn store across reopen, earliest/latest source retrieval, session separation and output bounds. Full MEMORY-01 crash/corruption recovery and RETRIEVE-01 evaluation, tokenizer-aware budgeting with actual per-slot capacity, summaries with lineage, explicit deletion/export policy and encrypted storage review remain separate gates. No context tier promotion or production change.

## Token-budgeted context assembly (P1, `aift.memory.fibonacci.v1/context-1`)

Every local-inference request is now assembled from the durable session under an explicit token budget instead of "the last 24 turns". `internal/uxi/fibonacci_context.go`:

- **Budget.** The configured usable context (`aiftd -context-tokens`, `AIFT_UXI_CONTEXT_TOKENS`, default 1024, the operator-observed F3 per-slot allocation) is funded in this order: the actual system prompt; an output reserve of 21/97 of the context (at least 128 tokens), sent as `max_tokens`; then the rest split 34:21:13 between recent exact turns, retrieved excerpts and summaries. No summary tier exists yet, so its share is redistributed 34:21 to the other two and reported as `redistributed_from_summaries`. Weights are heuristics, not authority.
- **Recent turns (Trunk).** A contiguous run of whole turns ending at the newest, at most 24; a turn is never split.
- **Retrieved excerpts (Leaves).** Older turns are searched with the `/recall` matcher using the current message's distinct content words; up to five excerpts with their source turn IDs are added to the system message, quoted and labelled as data, not instructions, and assistant excerpts as earlier generated text, not verified facts. `/recall` transcripts are never fed back.
- **Token counts.** llama.cpp's own `POST /tokenize` on the loopback model server when it answers, otherwise a pessimistic estimate (one token per three ASCII characters, one per other character); one basis per request, recorded as `context_token_basis`. Per-message chat-template overhead is a conservative allowance, not measured.
- **Impossible budgets** (system prompt + reply reserve do not fit, or the current message alone does not fit) are refused with a plain explanation; nothing is truncated and the user's message is stored in full.
- **Disclosure** on the assistant turn: `context_contract`, `context_tokens`, `context_budget`, per-tier token counts, `context_max_output`, `context_recent_turn_ids`, `memory_source_turn_ids`, `context_omitted_turns`.

Not done here: model-written summaries with lineage (Branches), embeddings, cross-session memory, deletion propagation, encryption review, and the measured CONTEXT-01 / RETRIEVE-01 gates. A configured context larger than the model's real per-slot `n_ctx` is still the operator's error to avoid; measure it first.

## Branches: extractive Fibonacci digests (`aift.memory.fibonacci.v1/branches-1`)

When history older than the recent window exists, the summaries share of the budget (13 of the
34:21:13 split) is no longer redistributed: it carries digests built by
`internal/uxi/fibonacci_digest.go`.

- **Recursive by age.** Older eligible turns are grouped newest-first into blocks of 8, 13, 21, 34,
  55, … turns (coarser the older they are, at most 12 blocks). Each block contributes up to three
  lines, chosen by distinct content words.
- **Extractive and model-independent.** A line is the exact first sentence (at most 160 characters)
  of one of the **user's own** messages. No model writes digests, so they cannot invent content, and
  assistant replies are never quoted, so generated text is not turned into remembered fact.
- **Provenance.** Each block records its first and last turn IDs, every source turn ID, and
  `source_sha256`, a SHA-256 over those turns' IDs, roles and content. `VerifyDigest` re-derives it
  from the store; an edited or deleted source turn makes the digest stale.
- **Deletion propagation by construction.** Digests are derived from the durable store on every
  request and never stored, so a deleted turn can never survive in a digest or index.
- **Disclosure.** `memory_digest_contract`, `memory_digests` (spans, hashes, quoted turn IDs) and
  `context_summary_tokens` are recorded on the assistant turn. Lines already retrieved verbatim are
  not repeated. With no older history, the share is redistributed as before.

Not yet: model-written abstractive summaries with lineage and quality scores, cross-session or
project memory (still single-session only), user-facing inspection/export/deletion UI for derived
data, encryption review, and the measured RETRIEVE-01 evaluation.
