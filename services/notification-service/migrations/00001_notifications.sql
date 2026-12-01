-- +goose Up
CREATE TABLE channels (
 organization_id uuid NOT NULL, project_id uuid NOT NULL, id uuid NOT NULL, kind text NOT NULL CHECK(kind IN ('email','slack','telegram','webhook')),
 destination text NOT NULL, enabled boolean NOT NULL DEFAULT true, PRIMARY KEY (organization_id,project_id,id)
);
CREATE TABLE routes (
 organization_id uuid NOT NULL, project_id uuid NOT NULL, channel_id uuid NOT NULL, state text NOT NULL CHECK(state IN ('triggered','acknowledged','resolved','reopened')),
 PRIMARY KEY (organization_id,project_id,channel_id,state),
 FOREIGN KEY (organization_id,project_id,channel_id) REFERENCES channels ON DELETE CASCADE
);
CREATE TABLE notification_tasks (
 organization_id uuid NOT NULL, incident_id uuid NOT NULL, revision bigint NOT NULL CHECK(revision>0), created_at timestamptz NOT NULL DEFAULT now(),
 PRIMARY KEY (organization_id,incident_id,revision)
);
CREATE TABLE delivery_attempts (
 organization_id uuid NOT NULL, incident_id uuid NOT NULL, revision bigint NOT NULL, channel_id uuid NOT NULL, delivery_id uuid NOT NULL,
 kind text NOT NULL, destination text NOT NULL, status text NOT NULL DEFAULT 'pending' CHECK(status IN ('pending','sent','rejected')),
 attempts integer NOT NULL DEFAULT 0, last_attempt_at timestamptz, last_error text NOT NULL DEFAULT '',
 PRIMARY KEY (organization_id,incident_id,revision,channel_id), UNIQUE(organization_id,delivery_id),
 FOREIGN KEY (organization_id,incident_id,revision) REFERENCES notification_tasks ON DELETE CASCADE
);
CREATE INDEX tasks_retention ON notification_tasks(created_at);
-- +goose StatementBegin
DO $$
DECLARE
 runtime text := regexp_replace(current_user,'_migrator$','_app');
 batch text := regexp_replace(current_user,'_migrator$','_batch');
 tab text;
BEGIN
 IF runtime=current_user THEN RAISE EXCEPTION 'migrator role required'; END IF;
 FOREACH tab IN ARRAY ARRAY['channels','routes','notification_tasks','delivery_attempts'] LOOP
 EXECUTE format('ALTER TABLE %I ENABLE ROW LEVEL SECURITY',tab);
 EXECUTE format('CREATE POLICY tenant ON %I USING (organization_id=NULLIF(current_setting(''app.org_id'',true),'''')::uuid)',tab);
 END LOOP;
 EXECUTE format('GRANT SELECT, INSERT ON channels,routes,notification_tasks,delivery_attempts TO %I',runtime);
 EXECUTE format('GRANT UPDATE(kind,destination,enabled) ON channels TO %I',runtime);
 EXECUTE format('GRANT DELETE ON routes TO %I',runtime);
 EXECUTE format('GRANT UPDATE(status,attempts,last_attempt_at,last_error) ON delivery_attempts TO %I',runtime);
 EXECUTE format('GRANT SELECT,DELETE ON notification_tasks TO %I',batch);
END $$;
-- +goose StatementEnd
-- +goose Down
DROP TABLE delivery_attempts,notification_tasks,routes,channels;
