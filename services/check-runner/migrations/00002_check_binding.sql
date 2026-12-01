-- +goose Up
ALTER TABLE checks ADD COLUMN binding_version bigint NOT NULL DEFAULT 1 CHECK (binding_version > 0);
CREATE INDEX checks_resource_idx ON checks (organization_id, project_id, resource_id);

-- Operational queue. Only the trigger can insert, and only the publisher can read and acknowledge.
CREATE TABLE check_binding_outbox (
    sequence bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    nonce uuid NOT NULL UNIQUE DEFAULT gen_random_uuid(),
    organization_id uuid NOT NULL,
    project_id uuid NOT NULL,
    resource_id uuid NOT NULL,
    check_id uuid NOT NULL UNIQUE,
    binding_version bigint NOT NULL,
    active boolean NOT NULL,
    deleted boolean NOT NULL DEFAULT false,
    captured_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    trace_parent text NOT NULL DEFAULT ''
);

CREATE INDEX check_binding_quota_idx ON check_binding_outbox (organization_id) WHERE deleted;
ALTER TABLE check_binding_outbox ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant ON check_binding_outbox USING (organization_id=nullif(current_setting('app.org_id',true),'')::uuid);

-- +goose StatementBegin
CREATE FUNCTION advance_check_binding() RETURNS trigger LANGUAGE plpgsql SET search_path = pg_catalog AS $$
BEGIN
    IF (NEW.resource_id, NEW.enabled) IS DISTINCT FROM (OLD.resource_id, OLD.enabled) THEN
        NEW.binding_version := OLD.binding_version + 1;
    END IF;
    RETURN NEW;
END $$;
-- +goose StatementEnd
CREATE TRIGGER advance_check_binding BEFORE UPDATE OF resource_id, enabled ON checks
    FOR EACH ROW EXECUTE FUNCTION advance_check_binding();

-- +goose StatementBegin
CREATE FUNCTION capture_check_binding() RETURNS trigger LANGUAGE plpgsql SECURITY DEFINER SET search_path = pg_catalog AS $$
DECLARE
    source public.checks%ROWTYPE;
    version bigint;
    active boolean;
BEGIN
    IF TG_OP = 'UPDATE' AND NEW.binding_version = OLD.binding_version THEN RETURN NULL; END IF;
    IF TG_OP = 'DELETE' THEN
        source := OLD;
        version := OLD.binding_version + 1;
        active := false;
    ELSE
        source := NEW;
        version := NEW.binding_version;
        active := NEW.enabled;
    END IF;
    INSERT INTO public.check_binding_outbox (organization_id,project_id,resource_id,check_id,binding_version,active,deleted,trace_parent)
        VALUES (source.organization_id,source.project_id,source.resource_id,source.id,version,active,TG_OP='DELETE',
            coalesce(current_setting('app.trace_parent', true),''))
        ON CONFLICT (check_id) DO UPDATE SET nonce=excluded.nonce, project_id=excluded.project_id,
            resource_id=excluded.resource_id, binding_version=excluded.binding_version, active=excluded.active,
            deleted=excluded.deleted, captured_at=excluded.captured_at, trace_parent=excluded.trace_parent;
    RETURN NULL;
END $$;
-- +goose StatementEnd
REVOKE ALL ON FUNCTION capture_check_binding() FROM PUBLIC;
CREATE TRIGGER capture_check_binding AFTER INSERT OR UPDATE OF resource_id, enabled OR DELETE ON checks
    FOR EACH ROW EXECUTE FUNCTION capture_check_binding();
INSERT INTO check_binding_outbox (organization_id,project_id,resource_id,check_id,binding_version,active,captured_at)
    SELECT organization_id,project_id,resource_id,id,binding_version,enabled,updated_at FROM checks;
-- +goose StatementBegin
DO $$
BEGIN
    EXECUTE format('GRANT SELECT (organization_id,deleted) ON check_binding_outbox TO %I', regexp_replace(current_user,'_migrator$','_app'));
    EXECUTE format('GRANT SELECT, DELETE ON check_binding_outbox TO %I', regexp_replace(current_user,'_migrator$','_batch'));
END $$;
-- +goose StatementEnd

-- +goose Down
DROP TRIGGER capture_check_binding ON checks;
DROP TRIGGER advance_check_binding ON checks;
DROP FUNCTION capture_check_binding(), advance_check_binding();
DROP TABLE check_binding_outbox;
DROP INDEX checks_resource_idx;
ALTER TABLE checks DROP COLUMN binding_version;
