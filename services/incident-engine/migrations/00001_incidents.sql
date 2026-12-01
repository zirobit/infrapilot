-- +goose Up
CREATE TABLE alert_rules (
 organization_id uuid NOT NULL, project_id uuid NOT NULL, resource_id uuid NOT NULL, check_id uuid NOT NULL,
 kind text NOT NULL CHECK (kind IN ('availability','duration_ms','tls_days_remaining')), id uuid NOT NULL,
 enabled boolean NOT NULL DEFAULT true, updated_at timestamptz NOT NULL DEFAULT now(),
 PRIMARY KEY (organization_id,id), UNIQUE(organization_id,project_id,resource_id,check_id,kind)
);
CREATE TABLE incident_cursors (
 organization_id uuid NOT NULL, rule_id uuid NOT NULL, incident_id uuid,
 state text NOT NULL DEFAULT '' CHECK (state IN ('','triggered','acknowledged','resolved','reopened')),
 revision bigint NOT NULL DEFAULT 0, observed_at timestamptz, changed_at timestamptz NOT NULL DEFAULT now(),
 PRIMARY KEY (organization_id,rule_id), UNIQUE(organization_id,incident_id),
 FOREIGN KEY (organization_id,rule_id) REFERENCES alert_rules(organization_id,id) ON DELETE CASCADE,
 CHECK ((state='' AND incident_id IS NULL AND revision=0) OR (state<>'' AND incident_id IS NOT NULL AND revision>0))
);
CREATE TABLE incident_timeline (
 organization_id uuid NOT NULL, incident_id uuid NOT NULL, revision bigint NOT NULL,
 state text NOT NULL, cause_id text NOT NULL, changed_at timestamptz NOT NULL DEFAULT now(),
 PRIMARY KEY (organization_id,incident_id,revision),
 FOREIGN KEY (organization_id,incident_id) REFERENCES incident_cursors(organization_id,incident_id) ON DELETE CASCADE
);
CREATE TABLE incident_outbox (
 id uuid PRIMARY KEY, destination text NOT NULL CHECK (destination IN ('incident.lifecycle.v1','notifications.deliver')),
 routing_key text NOT NULL, revision bigint NOT NULL, payload bytea NOT NULL, trace_parent text NOT NULL,
 created_at timestamptz NOT NULL DEFAULT now(), sent_at timestamptz,
 UNIQUE(destination,routing_key,revision)
);
CREATE INDEX incident_outbox_pending ON incident_outbox(destination,created_at,id) WHERE sent_at IS NULL;
CREATE INDEX incident_outbox_order ON incident_outbox(destination,routing_key,revision) WHERE sent_at IS NULL;
CREATE INDEX incident_outbox_sent ON incident_outbox(sent_at) WHERE sent_at IS NOT NULL;
CREATE INDEX incident_timeline_retention ON incident_timeline(changed_at);
CREATE INDEX incident_cursor_retention ON incident_cursors(changed_at);
ALTER TABLE alert_rules ENABLE ROW LEVEL SECURITY;
ALTER TABLE incident_cursors ENABLE ROW LEVEL SECURITY;
ALTER TABLE incident_timeline ENABLE ROW LEVEL SECURITY;
-- +goose StatementBegin
DO $$
DECLARE
 runtime text := regexp_replace(current_user,'_migrator$','_app');
 batch text := regexp_replace(current_user,'_migrator$','_batch');
 tab text;
BEGIN
 IF runtime=current_user THEN RAISE EXCEPTION 'migrator role required'; END IF;
 FOREACH tab IN ARRAY ARRAY['alert_rules','incident_cursors','incident_timeline'] LOOP
 EXECUTE format('CREATE POLICY tenant ON %I USING (organization_id=NULLIF(current_setting(''app.org_id'',true),'''')::uuid)',tab);
 END LOOP;
 EXECUTE format('GRANT SELECT, INSERT ON alert_rules,incident_cursors,incident_timeline TO %I',runtime);
 EXECUTE format('GRANT UPDATE(enabled,updated_at) ON alert_rules TO %I',runtime);
 EXECUTE format('GRANT UPDATE(incident_id,state,revision,observed_at,changed_at) ON incident_cursors TO %I',runtime);
 EXECUTE format('GRANT INSERT ON incident_outbox TO %I',runtime);
 EXECUTE format('GRANT SELECT, DELETE ON incident_outbox,incident_cursors,incident_timeline,alert_rules TO %I',batch);
 EXECUTE format('GRANT UPDATE(sent_at) ON incident_outbox TO %I',batch);
END $$;
-- +goose StatementEnd
-- +goose Down
DROP TABLE incident_outbox,incident_timeline,incident_cursors,alert_rules;
