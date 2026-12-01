# Event contracts

Protobuf definitions live in `contracts/proto/infrapilot/<domain>/v1/`. This file documents conventions.

- Every message on Kafka or RabbitMQ is an `infrapilot.events.v1.Envelope`.
- `event_id`: UUIDv7, unique per event, used for dedup.
- `event_type`: `<domain>.<entity>.<past-tense-verb>` for events (e.g. `incident.incident.opened`),
  `<domain>.<verb>` for tasks (e.g. `notifications.deliver`).
- `schema_version`: integer, starts at 1. Consumers must support all versions still produced.
- `organization_id`: always set for tenant data.
- `trace_parent`: W3C traceparent of the producing span; also set as a Kafka/AMQP header.
- Kafka key: see `docs/architecture/data.md` §3. Ordering is per key only.
- `resource.state.v1` uses `controlplane.resource.changed` for resource lifecycle changes. A purged
  resource is represented by a Kafka tombstone with its envelope in the `infrapilot-envelope` header
  (ADR-0031).
- Adding optional fields is non-breaking. Removing/renaming/retyping fields is breaking → new `v2`.
- `buf breaking` against the main branch blocks breaking changes in CI.

- `checks.lifecycle.v1` carries a compacted `CheckLifecycle` snapshot keyed by organization and check. Reassignment, disabling, re-enabling and deletion advance the binding version. Permanent deletion publishes an inactive event followed by a Kafka tombstone carrying the same envelope in its `infrapilot-envelope` header. See [ADR-0035](../../docs/adr/0035-check-binding-lifecycle.md).
- `incident.lifecycle.v1` uses an `IncidentTransition` payload. Consumers order transitions by the per-incident revision.
- `notifications.deliver` uses a `DeliverNotification` payload. An incident revision keeps its delivery identity across retries. Provider credentials stay in the notification service.
