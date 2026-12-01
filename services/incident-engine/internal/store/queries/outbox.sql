-- name: ClaimIncidentMessage :one
SELECT o.id, o.routing_key, o.trace_parent, o.payload
FROM incident_outbox AS o
WHERE o.destination = $1 AND o.sent_at IS NULL
  AND NOT EXISTS (
    SELECT 1 FROM incident_outbox AS earlier
    WHERE earlier.destination = o.destination AND earlier.routing_key = o.routing_key
      AND earlier.revision < o.revision AND earlier.sent_at IS NULL
  )
ORDER BY o.created_at, o.id
LIMIT 1 FOR UPDATE OF o SKIP LOCKED;

-- name: MarkIncidentMessageSent :exec
UPDATE incident_outbox SET sent_at = clock_timestamp() WHERE id = $1;

-- name: IncidentBacklog :one
SELECT count(*) AS pending, coalesce(extract(epoch FROM now() - min(created_at)), 0)::float8 AS oldest_seconds
FROM incident_outbox WHERE sent_at IS NULL;
