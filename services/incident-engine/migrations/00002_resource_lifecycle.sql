-- +goose Up
CREATE TABLE incident_resources (
 organization_id uuid NOT NULL, resource_id uuid NOT NULL, project_id uuid NOT NULL, revision bigint NOT NULL CHECK(revision>0),
 active boolean NOT NULL, changed_at timestamptz NOT NULL,
 PRIMARY KEY (organization_id,resource_id)
);
ALTER TABLE incident_resources ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant ON incident_resources USING (organization_id=NULLIF(current_setting('app.org_id',true),'')::uuid);
CREATE INDEX incident_resources_retention ON incident_resources(changed_at) WHERE NOT active;
-- +goose StatementBegin
DO $$
DECLARE
 runtime text := regexp_replace(current_user,'_migrator$','_app');
 batch text := regexp_replace(current_user,'_migrator$','_batch');
BEGIN
 IF runtime=current_user THEN RAISE EXCEPTION 'migrator role required'; END IF;
 EXECUTE format('GRANT SELECT,INSERT,UPDATE ON incident_resources TO %I',runtime);
 EXECUTE format('GRANT SELECT,DELETE ON incident_resources TO %I',batch);
END $$;
-- +goose StatementEnd
-- +goose Down
DROP TABLE incident_resources;
