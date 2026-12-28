# Mysterion Zenith: OS application integration

Mysterion Zenith — Federation Automation Studio is the application-facing name for the existing Federation automation worker. GitHub App 5861093 retains its recorded provider identity, AIFT Federation Automation, until its registration is independently verified. The native package, service, queue, credentials and authority contracts are unchanged. This naming change does not establish live execution or production readiness.

The existing Go CLI and Federation Console read the existing Python worker's
aggregate /healthz contract. They do not create another scheduler or worker.

Configure AIFT_AUTOMATION_URL in the CLI environment and the owner-managed
aiftd process environment to the worker's actual literal loopback HTTP origin,
with explicit port. No endpoint is assumed. The worker and aiftd both have
historically defaulted to 8787; use distinct operator-confirmed ports if
co-located. A running aiftd process cannot pick up a changed service environment
until its owner authorizes and performs a restart or replacement. Defer the
feature until that maintenance is approved; never restart the worker merely to
enable observation. Never expose the worker health or jobs API publicly.

After configuration, run aift automation status. The existing Console system
panel uses the same observer via GET /v1/system. A missing or unavailable
worker is represented explicitly, and CLI status returns nonzero. The observer
does not use proxies, follow redirects, accept remote hosts or request job
payloads. It has a two-second deadline and bounded response size. The Console
labels the result as a page-load snapshot, not a continuously refreshed status.

An observed queue is not authenticated App identity or completed engineering.
Identity verification remains false. Use the existing worker check-auth
procedure and independently verify receipts on the authorized worker host.
The observer introduces no credentials, permission or launch authority. The
optional paired bridge below requires its own status-only credential; no live
credential or production configuration is changed by this implementation.
App registry launch remains plan-only.

Rollback: revert the integration commit through the existing review process,
or unset AIFT_AUTOMATION_URL to disable observation. Disable the optional
bridge by unsetting AIFT_OS_STATUS_TOKEN. Running daemons require an
owner-authorized restart or replacement to apply either environment change.
No queue data is changed.

## Optional paired Universal Desktop bridge

The dedicated GET /v1/automation/status endpoint returns protocol
aift-os-automation/1 and only the aggregate observation. It is disabled
unless the daemon is configured with its existing owner credential and a
distinct AIFT_OS_STATUS_TOKEN (32–512 printable non-space ASCII characters).
Provision a high-entropy status-only secret through the protected service
environment; never reuse AIFT_UXI_TOKEN. The status credential cannot access
any other authenticated route, and the owner credential cannot access this
dedicated route. The gateway uses the same status-only secret in a private
0600 file, never the OS owner credential. No browser directly accesses this
endpoint. No CORS changes. Existing local console and CLI behavior is unchanged.
