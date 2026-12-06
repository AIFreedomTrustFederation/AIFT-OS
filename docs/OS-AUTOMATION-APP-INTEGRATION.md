# OS application and Federation Automation integration

The existing Go CLI and Federation Console read the existing Python worker's
aggregate /healthz contract. They do not create another scheduler or worker.

Configure AIFT_AUTOMATION_URL in the CLI environment and the owner-managed
aiftd process environment to the worker's actual literal loopback HTTP origin,
with explicit port. No endpoint is assumed. The worker and aiftd both have
historically defaulted to 8787; use distinct operator-confirmed ports if
co-located. Do not change or restart existing services merely to enable this
feature. Never expose the worker health or jobs API publicly.

After configuration, run aift automation status. The existing Console system
panel uses the same observer via GET /v1/system. A missing or unavailable
worker is represented explicitly, and CLI status returns nonzero. The observer
does not use proxies, follow redirects, accept remote hosts or request job
payloads. It has a two-second deadline and bounded response size.

An observed queue is not authenticated App identity or completed engineering.
Identity verification remains false. Use the existing worker check-auth
procedure and independently verify receipts on the authorized worker host.
No new permission, launch authority, credentials or production configuration
is introduced. App registry launch remains plan-only.

Rollback: revert the integration commit through the existing review process,
or unset AIFT_AUTOMATION_URL to disable observation. No queue data is changed.
