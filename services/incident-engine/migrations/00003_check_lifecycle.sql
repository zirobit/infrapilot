-- +goose Up
ALTER TABLE incident_resources ADD COLUMN verified_at timestamptz NOT NULL DEFAULT '-infinity';
CREATE INDEX incident_resources_verify ON incident_resources(verified_at,organization_id,resource_id) WHERE active;
CREATE TABLE incident_checks (
 organization_id uuid NOT NULL, check_id uuid NOT NULL, project_id uuid NOT NULL, resource_id uuid NOT NULL,
 binding_version bigint NOT NULL CHECK(binding_version>0), active boolean NOT NULL, changed_at timestamptz NOT NULL, authoritative_at timestamptz,
 PRIMARY KEY (organization_id,check_id)
);
ALTER TABLE incident_checks ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant ON incident_checks USING (organization_id=NULLIF(current_setting('app.org_id',true),'')::uuid);
CREATE INDEX incident_checks_retention ON incident_checks(changed_at) WHERE NOT active;
CREATE INDEX incident_rules_check ON alert_rules(organization_id,check_id);
CREATE INDEX incident_rules_resource ON alert_rules(organization_id,project_id,resource_id);
ALTER TABLE incident_cursors ADD COLUMN verified_at timestamptz, ADD COLUMN binding_version bigint NOT NULL DEFAULT 1;
CREATE INDEX incident_reconciliation ON incident_cursors(verified_at NULLS FIRST,organization_id,rule_id)
 WHERE state IN ('triggered','acknowledged','reopened');
-- +goose StatementBegin
DO $$
DECLARE
 runtime text := regexp_replace(current_user,'_migrator$','_app');
 batch text := regexp_replace(current_user,'_migrator$','_batch');
BEGIN
 EXECUTE format('GRANT SELECT, INSERT, UPDATE ON incident_checks TO %I',runtime);
 EXECUTE format('GRANT SELECT, DELETE ON incident_checks TO %I',batch);
 EXECUTE format('GRANT UPDATE(verified_at,binding_version) ON incident_cursors TO %I',runtime);
END $$;
-- +goose StatementEnd
-- +goose Down
DROP INDEX incident_resources_verify;
ALTER TABLE incident_resources DROP COLUMN verified_at;
DROP INDEX incident_reconciliation;
ALTER TABLE incident_cursors DROP COLUMN verified_at, DROP COLUMN binding_version;
DROP INDEX incident_rules_check;
DROP INDEX incident_rules_resource;
DROP TABLE incident_checks;
