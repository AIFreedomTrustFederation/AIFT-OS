# Federation node announcements (pilot candidate)

The existing remote controller and worker now have an opt-in, signed informational channel.
It does not execute email content, send SMTP, mint GitHub tokens, start another service, or
give workers publishing privileges. The local operator uses the existing owner-only signing
key handling and a separately authorized publisher trust pin. The controller database holds
the immutable audience snapshot and per-node offers/acknowledgements; the node stores the
verified message in an owner-only SQLite inbox before sending a signed acknowledgement.

Commission only after independent review and explicit operator authorization. Configure
`AIFT_ANNOUNCEMENT_PUBLISHER_PUBLIC_KEY` on controller and nodes; configure
`AIFT_ANNOUNCEMENT_INBOX` on nodes to a private owner directory. Do not place keys, node
inventories or message contents in GitHub. Controller pause blocks new campaigns and polling.
A separate publisher private key remains on an authorized local operator host, not workers.

Local authorized publisher:

```sh
python -m federation_automation.node_announcements --db /path/to/existing/controller.db \
  --publisher-public-key /path/to/publisher-public.pem publish \
  --publisher-key /path/to/private.pem --campaign-id release-unique-id \
  --subject 'Federation release notice' --body-file /path/to/notice.txt --ttl 86400
python -m federation_automation.node_announcements --db /path/to/existing/controller.db \
  --publisher-public-key /path/to/publisher-public.pem status --campaign-id release-unique-id
```

Pilot caps: 300 active enrolled nodes per campaign, 3,000 outstanding deliveries, ten
offers per poll, eight offers with bounded backoff and expiry (at most seven days).
Controller admission also caps all retained delivery rows (including acknowledged, expired,
and exhausted history) at 12,000; each node inbox admits at most 3,000 unique campaigns.
At capacity new work is refused, while identical existing campaign IDs and valid inbox retries
remain idempotent. The caps are pilot row-count ceilings, not disk byte quotas or a data-erasure
policy. No automatic deletion, eviction or campaign-ID reuse is authorized. Before commissioning,
review a durable, privacy-preserving archival and retention policy, storage sizing and safe recovery
at capacity; existing data and acknowledgement evidence must not be silently discarded.
Same campaign ID and content is idempotent; changed content is refused. A new enrollment
does not expand an old campaign. Revoked nodes and changed enrollment keys cannot receive
old envelopes; a revoked worker cannot silently reactivate itself. Status distinguishes
acknowledged, queued, expired, exhausted and excluded. A signed acknowledgement is a
node's claim of durable local receipt, not independent proof of physical receipt or
external mail delivery. No email addresses or message bodies are included in status.
Production requires real two-node acceptance, revocation, offline reconnect, rollback,
resource and retention policy review, publisher key lifecycle, and independent evidence.
Do not use this to send secrets, personal member data, or executable commands.

The SMTP distribution adapter and optional operator email remain separate follow-on work
using VPS mail relay with authorized recipients and reserved transactional capacity.
