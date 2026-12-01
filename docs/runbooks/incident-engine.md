# Incident engine

Each project check has an availability rule. Duration and certificate-expiry signals open separate incidents. The first failure opens a timeline, and a recovery resolves it. A later recurrence reopens the same incident. Disabling a rule or retiring a resource resolves an active incident. Enabling a rule arms it for the next observation.

Use the project's `GET /incidents` endpoint to find the incident and rule IDs. Read `GET /incidents/{incident_id}/timeline` for the history. Use `PUT /incidents/{incident_id}/acknowledgment` with its current `expected_revision` to acknowledge an active incident. A stale revision returns HTTP 409. A repeated acknowledgment is idempotent. Both list endpoints return up to 100 entries and accept the last returned incident ID or revision as the next cursor. [Public API](../../contracts/openapi/public.yaml)

## Outbox backlog

Compare the pending count and oldest age on the incident dashboard. The engine publishes lifecycle events to Kafka and delivery commands to RabbitMQ independently. Check the dependencies, credentials and quorum availability for the affected destination. Once confirms resume, the dispatcher retries the original envelope in incident revision order. Deleting pending rows loses transitions.

## Delayed detection

Inspect lag for Kafka group `incident-engine-v1` on check results, signals and resource lifecycle events. Check PostgreSQL pool saturation and lock waits. On a new deployment, the group can have a backlog from before its first assignment. Distinguish catch-up time from steady-state detection latency on the dashboard. Invalid observations go to the corresponding topic's dead-letter topic.

## Retention

Settled outbox records are eligible for removal after seven days. The retention worker prunes timeline entries older than 400 days and quiet, enabled rules after 400 days. Disabled-rule settings persist while the check exists and expire 400 days after its confirmed permanent deletion. Active incidents retain their current state. The runtime and maintenance pools use separate database roles.

Disabling or deleting a check resolves its active incidents. Reassigning the check also retires incidents for its former binding. Re-enabling a check preserves its alert-rule settings and arms it for a new observation. A lifecycle revision can arrive more than once or arrive after a newer check result.

After extended downtime, the engine consults the check runner and the control plane over mTLS before opening an incident from stale inventory. It also rechecks open incidents hourly and stale check bindings and active resource entries after six days. Confirming a retired resource resolves its open incidents immediately in bounded batches. The checks use bounded pages. If reconciliation stalls, inspect connectivity to both services on port 9090 and the `binding-reconciliation` worker logs.
