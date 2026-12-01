-- +goose Up
-- Older deployments can have an operator-disabled rule, no open incident and no
-- surviving lifecycle record. Seed its scope so the inventory sweep can confirm
-- deletion or preserve the operator's settings for a still-live check.
INSERT INTO incident_checks(organization_id,check_id,project_id,resource_id,binding_version,active,changed_at)
SELECT DISTINCT ON (a.organization_id,a.check_id)
 a.organization_id,a.check_id,a.project_id,a.resource_id,c.binding_version,true,'-infinity'::timestamptz
FROM alert_rules a JOIN incident_cursors c ON c.organization_id=a.organization_id AND c.rule_id=a.id
ORDER BY a.organization_id,a.check_id,c.binding_version DESC,c.observed_at DESC NULLS LAST,a.id
ON CONFLICT(organization_id,check_id) DO NOTHING;

-- +goose Down
-- The seeded bindings may already have advanced through Kafka or owner verification.
SELECT 1;
