# Check runner

The check runner owns definitions, leases, guarded probes, the resource projection, and its
result outbox. A lease is fenced by owner and epoch. A stale worker cannot advance the schedule
or publish an effective second result for the same scheduled slot.

## Configuration and rollout

- Apply the migration with `MIGRATION_DATABASE_URL` before starting replicas. Use distinct
  `DATABASE_URL` and `BATCH_DATABASE_URL` credentials. The batch role may claim across tenants;
  the app role remains subject to tenant RLS.
- Provision `resource.state.v1` and `check.results.v1` before starting. Set `KAFKA_BROKERS` and
  the workload's Kafka credentials. Set `CONTROL_PLANE_*` for the mTLS authorization client and
  `EDGE_IDENTITIES` to the gateway workload identity.
- Set `PROBE_DENY_CIDRS` for additional deployment networks. The application rejects special,
  private, and link-local addresses at resolution and socket creation; a Kubernetes egress policy
  must also restrict reachable networks. Never grant the pod access to cloud metadata addresses.
- Budget `WORKERS` and `TENANT_CONCURRENCY` alongside database connections. Keep the shared
  tenant limit at or below the documented policy unless a new ADR changes it.

## CheckRunnerSchedulingDrift

The alert fires when the measured p95 delay between scheduled and started probes exceeds five
seconds for ten minutes. Compare the pending due-check count, active workers, database claim
latency, resource projection age, and node CPU. Check that the projection partition is caught up;
do not bypass its generation fence to increase throughput. Scale workers only after checking
database pool and tenant concurrency limits. Record a profile and trace before changing claim SQL.

## CheckRunnerOutboxBacklog

The alert fires when the oldest committed unsent result exceeds five minutes. Check Kafka
availability, topic ACLs, and broker latency. Keep the outbox rows intact while restoring the
publisher. A retry may emit the same envelope again; the downstream consumer deduplicates it.

## Stale leases and probe safety

Inspect `checkrunner_fenced_completions_total` after pod restarts or a database pause. A small
number may reflect reclaimed leases; sustained growth needs a worker and database latency trace.
For a suspected SSRF attempt, review sanitized probe result codes and check the service egress
policy. Probe results never include response bodies or raw connection error strings.

## Binding publication and orphan checks

The outbox backlog gauges include unsent probe results and check binding changes. If checks move or retire while their incidents stay open, inspect the oldest pending row in `check_binding_outbox` and the read-committed consumer lag on `checks.lifecycle.v1`. Verify that every runner replica uses the same `KAFKA_DEPLOYMENT_ID` and that the Kafka principal can use its transactional ID. The incident engine also needs mTLS access to the runner’s `GetCheckLifecycle` method.

A soft-deleted resource keeps its check definitions during recovery. A permanent inventory retirement frees their quota once the broker commits the terminal event and tombstone. Pending updates coalesce per check. During a broker outage the runner keeps disabled checks and unacknowledged retirements within the organization quota. After a compacted-topic rebuild the runner verifies missing scopes against control-plane. If quota stays occupied, inspect the `resource-retirement` worker logs and its `GetResourceLifecycle` permission. A failed lookup preserves the definitions for retry.
