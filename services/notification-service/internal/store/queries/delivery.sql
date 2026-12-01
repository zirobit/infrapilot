-- name: RecordNotificationTask :execrows
INSERT INTO notification_tasks (organization_id, incident_id, revision)
VALUES ($1, $2, $3) ON CONFLICT DO NOTHING;

-- name: FreezeDeliveryRoutes :exec
INSERT INTO delivery_attempts (organization_id, incident_id, revision, channel_id, delivery_id, kind, destination)
SELECT c.organization_id, sqlc.arg(incident_id)::uuid, sqlc.arg(revision)::bigint, c.id, gen_random_uuid(), c.kind, c.destination
FROM channels c JOIN routes r ON r.organization_id = c.organization_id AND r.project_id = c.project_id AND r.channel_id = c.id
WHERE c.organization_id = sqlc.arg(organization_id) AND c.project_id = sqlc.arg(project_id)
  AND r.state = sqlc.arg(state) AND c.enabled;

-- name: PendingDeliveryChannels :many
SELECT channel_id FROM delivery_attempts
WHERE organization_id = $1 AND incident_id = $2 AND revision = $3 AND status IN ('pending','rejected')
ORDER BY channel_id;
