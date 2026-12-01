# ADR-0034: Incident correlation and notification delivery

- Status: accepted
- Decider: claude-senior

A check can fail repeatedly during one outage. Check results and threshold signals can also arrive twice or arrive out of order. An organization needs one incident timeline for each affected check and rule.

The correlation key includes organization, project, resource, check and rule. Availability and threshold rules have independent cursors. The incident engine serializes observations for each key in PostgreSQL and advances the source watermark even for a healthy check with no incident. A duplicate or earlier scheduled observation cannot reverse a later decision. The first firing observation opens an incident, recovery resolves it, and a later recurrence reopens it. An operator can acknowledge an active incident. Each effective transition increments a revision and records its timeline entry, lifecycle event and notification task in one transaction. Acknowledgment requires the caller’s expected revision and preserves the observation watermark. A delayed acknowledgment from a previous outage cannot acknowledge a new recurrence.

One incident per failing observation would inflate on-call volume. Correlation by resource alone would merge unrelated checks. A per-key cursor costs one row for each monitored rule and check, but lets distinct rules fail and recover independently.

Notification routes select channels within the same organization and project. A task freezes the matching delivery set on its first durable processing. A successful delivery is remembered by incident revision and channel. Retries reuse a stable delivery ID. Where a provider lacks idempotency support, a process failure after remote acceptance and before the database commit can cause a repeat delivery. An SMTP Message-ID helps correlate such messages. Signed webhooks carry a delivery ID and an HMAC of the request. Secrets are resolved by the service at send time and never enter broker payloads.

Viewers can read incidents and timelines. Operators can also acknowledge incidents and manage alert rules. Administrators and owners can configure project notification channels. Project read and write API keys inherit the matching incident capabilities only within their project. Channel management requires an administrator or owner identity. The two services can delegate the end-user permission check to the control plane over mTLS.
