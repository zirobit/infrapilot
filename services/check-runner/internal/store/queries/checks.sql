-- name: EnsureOrganization :exec
INSERT INTO check_organizations (organization_id) VALUES (@organization_id) ON CONFLICT DO NOTHING;

-- name: LockOrganization :one
SELECT organization_id FROM check_organizations WHERE organization_id = @organization_id FOR UPDATE;

-- name: CountChecks :one
SELECT ((SELECT count(*) FROM checks c WHERE c.organization_id = sqlc.arg(organization_id)::uuid) +
    (SELECT count(*) FROM check_binding_outbox o WHERE o.organization_id = sqlc.arg(organization_id)::uuid AND o.deleted))::bigint AS total;

-- name: TryIdempotencyLock :one
SELECT pg_try_advisory_xact_lock(hashtextextended(@lock_key::text, 3))::boolean;

-- name: GetIdempotency :one
SELECT fingerprint, check_id FROM check_idempotency
WHERE organization_id = @organization_id AND principal_key = @principal_key AND key = @key
  AND created_at >= now() - interval '24 hours';

-- name: SaveIdempotency :exec
INSERT INTO check_idempotency (organization_id, principal_key, key, fingerprint, check_id)
VALUES (@organization_id, @principal_key, @key, @fingerprint, @check_id)
ON CONFLICT (organization_id, principal_key, key) DO UPDATE
SET fingerprint = excluded.fingerprint, check_id = excluded.check_id, created_at = excluded.created_at;

-- name: CreateCheck :one
INSERT INTO checks (id, organization_id, project_id, resource_id, kind, target, port, interval_seconds,
    timeout_seconds, enabled, max_duration_ms, min_tls_days, next_run_at)
VALUES (@id, @organization_id, @project_id, @resource_id, @kind, @target, @port, @interval_seconds,
    @timeout_seconds, @enabled, sqlc.narg(max_duration_ms), sqlc.narg(min_tls_days),
    now() + sqlc.arg(jitter_ms)::integer * interval '1 millisecond')
RETURNING *;

-- name: GetCheck :one
SELECT * FROM checks WHERE organization_id = @organization_id AND project_id = @project_id AND id = @id;

-- name: ListChecks :many
SELECT * FROM checks WHERE organization_id = @organization_id AND project_id = @project_id AND id > @after_id
ORDER BY id LIMIT @limit_count;

-- name: UpdateCheck :one
UPDATE checks SET resource_id = @resource_id, kind = @kind, target = @target, port = @port,
    interval_seconds = @interval_seconds, timeout_seconds = @timeout_seconds, enabled = @enabled,
    max_duration_ms = sqlc.narg(max_duration_ms), min_tls_days = sqlc.narg(min_tls_days),
    threshold_version = threshold_version + 1, updated_at = now(), lease_epoch = lease_epoch + 1,
    lease_owner = NULL, lease_until = NULL, next_run_at = greatest(next_run_at, now())
WHERE organization_id = @organization_id AND project_id = @project_id AND id = @id
RETURNING *;

-- name: DeleteCheck :execrows
DELETE FROM checks WHERE organization_id = @organization_id AND project_id = @project_id AND id = @id;

-- name: LockDueOrganizations :many
    SELECT org.organization_id
    FROM check_organizations org
    JOIN LATERAL (
        SELECT c.next_run_at
        FROM checks c
        JOIN resource_projection r ON r.organization_id = c.organization_id AND r.resource_id = c.resource_id
          AND r.project_id = c.project_id AND r.active
        JOIN resource_partitions p ON p.kafka_partition = r.kafka_partition AND p.generation = r.generation
          AND p.rebuild_since IS NULL AND p.caught_up_at >= now() - interval '6 days'
        WHERE c.organization_id = org.organization_id AND c.enabled AND c.next_run_at <= now()
          AND (c.lease_until IS NULL OR c.lease_until <= now())
        ORDER BY c.next_run_at LIMIT 1
    ) oldest ON true
    WHERE (SELECT count(*) FROM checks leased WHERE leased.organization_id = org.organization_id
              AND leased.lease_owner IS NOT NULL AND leased.lease_until > now()) < sqlc.arg(tenant_limit)::integer
    ORDER BY oldest.next_run_at, org.organization_id
    LIMIT sqlc.arg(worker_limit)::integer
    FOR UPDATE OF org SKIP LOCKED;

-- name: ClaimChecks :many
WITH due AS MATERIALIZED (
    SELECT d.id, d.next_run_at
    FROM unnest(sqlc.arg(organizations)::uuid[]) AS org(organization_id)
    JOIN LATERAL (
        SELECT c.id, c.next_run_at
        FROM checks c
        JOIN resource_projection r ON r.organization_id = c.organization_id AND r.resource_id = c.resource_id
          AND r.project_id = c.project_id AND r.active
        JOIN resource_partitions p ON p.kafka_partition = r.kafka_partition AND p.generation = r.generation
          AND p.rebuild_since IS NULL AND p.caught_up_at >= now() - interval '6 days'
        WHERE c.organization_id = org.organization_id AND c.enabled AND c.next_run_at <= now()
          AND (c.lease_until IS NULL OR c.lease_until <= now())
        ORDER BY c.next_run_at, c.id
        LIMIT greatest(0, sqlc.arg(tenant_limit)::integer - (
            SELECT count(*) FROM checks leased WHERE leased.organization_id = org.organization_id
              AND leased.lease_owner IS NOT NULL AND leased.lease_until > now()))
        FOR UPDATE OF c SKIP LOCKED
    ) d ON true
    ORDER BY d.next_run_at, d.id LIMIT sqlc.arg(worker_limit)::integer
)
UPDATE checks c SET lease_owner = sqlc.arg(owner)::uuid, lease_epoch = c.lease_epoch + 1,
    lease_until = now() + (c.timeout_seconds + 5) * interval '1 second'
FROM due WHERE c.id = due.id
RETURNING c.*;

-- name: CompleteCheck :execrows
-- An expired lease updates zero rows and cannot generate an outbox record.
WITH completed AS (
    UPDATE checks c SET lease_owner = NULL, lease_until = NULL,
        next_run_at = greatest(c.next_run_at + c.interval_seconds * interval '1 second', now())
          + sqlc.arg(jitter_ms)::integer * interval '1 millisecond',
        last_outcome = sqlc.arg(last_outcome), last_observed_at = sqlc.arg(last_observed_at)
    WHERE c.id = sqlc.arg(check_id) AND c.organization_id = sqlc.arg(organization_id) AND c.enabled
      AND c.next_run_at = sqlc.arg(next_run_at) AND c.lease_epoch = sqlc.arg(lease_epoch) AND c.lease_owner = sqlc.arg(lease_owner)
      AND c.lease_until > now()
      AND EXISTS (
        SELECT 1 FROM resource_projection r
        JOIN resource_partitions p ON p.kafka_partition = r.kafka_partition AND p.generation = r.generation
          AND p.rebuild_since IS NULL AND p.caught_up_at >= now() - interval '6 days'
        WHERE r.organization_id = c.organization_id AND r.resource_id = c.resource_id
          AND r.project_id = c.project_id AND r.active
      )
    RETURNING c.id, c.organization_id
)
INSERT INTO check_result_outbox (id, routing_key, trace_parent, payload)
SELECT sqlc.arg(event_id)::uuid, organization_id::text || '/' || id::text, sqlc.arg(trace_parent)::text, sqlc.arg(payload)::bytea
FROM completed;

-- name: NextResults :many
SELECT o.* FROM check_result_outbox o WHERE o.sent_at IS NULL
  AND NOT EXISTS (SELECT 1 FROM check_result_outbox prior
    WHERE prior.routing_key = o.routing_key AND prior.sent_at IS NULL AND (prior.created_at, prior.id) < (o.created_at, o.id))
ORDER BY o.created_at, o.id LIMIT 128 FOR UPDATE OF o SKIP LOCKED;

-- name: MarkResultsSent :exec
UPDATE check_result_outbox SET sent_at = now() WHERE id = ANY(sqlc.arg(ids)::uuid[]);

-- name: PendingResults :one
SELECT count(*) AS pending, coalesce(extract(epoch FROM now() - min(created_at))::double precision, 0)::double precision AS oldest_seconds
FROM (
    SELECT created_at FROM check_result_outbox WHERE sent_at IS NULL
    UNION ALL SELECT captured_at AS created_at FROM check_binding_outbox
) AS outstanding;

-- name: PruneResults :execrows
DELETE FROM check_result_outbox WHERE id IN
  (SELECT id FROM check_result_outbox WHERE sent_at < now() - interval '7 days' ORDER BY sent_at LIMIT 1000 FOR UPDATE SKIP LOCKED);

-- name: PruneIdempotency :execrows
DELETE FROM check_idempotency WHERE (organization_id, principal_key, key) IN
  (SELECT organization_id, principal_key, key FROM check_idempotency
   WHERE created_at < now() - interval '24 hours' ORDER BY created_at LIMIT 1000);

-- name: BindingBatch :many
SELECT * FROM check_binding_outbox ORDER BY sequence LIMIT 128;

-- name: AckBindingBatch :exec
DELETE FROM check_binding_outbox WHERE nonce = ANY(@nonces::uuid[]);

-- name: MissingResourceScopes :many
SELECT DISTINCT c.organization_id, c.project_id, c.resource_id FROM checks c
WHERE (c.organization_id, c.project_id, c.resource_id) > (@after_org::uuid, @after_project::uuid, @after_resource::uuid)
AND NOT EXISTS (
    SELECT 1 FROM resource_projection r JOIN resource_partitions p
        ON p.kafka_partition = r.kafka_partition AND p.generation = r.generation
    WHERE r.organization_id = c.organization_id AND r.project_id = c.project_id AND r.resource_id = c.resource_id
)
ORDER BY c.organization_id, c.project_id, c.resource_id LIMIT 32;

-- name: DeletePurgedResourceChecks :execrows
DELETE FROM checks WHERE organization_id = $1 AND project_id = $2 AND resource_id = $3;
