-- +goose Up
-- Null identifies a pre-upgrade threshold with unknown resource ownership. Its first
-- post-upgrade observation reestablishes the binding and emits any firing threshold.
ALTER TABLE threshold_state ADD COLUMN resource_id uuid;
ALTER TABLE threshold_state ADD COLUMN binding_version bigint NOT NULL DEFAULT 1;
-- The old rollup schema stays writable during rolling upgrades. The new aggregate follows
-- raw changes from either binary and keys ownership by resource. Both use the same retention.
CREATE TABLE check_resource_rollups (LIKE check_rollups INCLUDING DEFAULTS);
ALTER TABLE check_resource_rollups ADD PRIMARY KEY (organization_id,check_id,resource_id,bucket_start);
CREATE INDEX check_resource_rollups_retention_idx ON check_resource_rollups (bucket_start);
ALTER TABLE check_resource_rollups ENABLE ROW LEVEL SECURITY;
CREATE POLICY tenant ON check_resource_rollups
    USING (organization_id = nullif(current_setting('app.org_id',true),'')::uuid)
    WITH CHECK (organization_id = nullif(current_setting('app.org_id',true),'')::uuid);
-- +goose StatementBegin
DO $$
DECLARE prefix text := regexp_replace(current_user,'_migrator$','');
BEGIN
    EXECUTE format('GRANT SELECT, INSERT, UPDATE ON check_resource_rollups TO %I',prefix || '_app');
    EXECUTE format('GRANT SELECT ON check_resource_rollups TO %I',prefix || '_reader');
    EXECUTE format('GRANT SELECT, DELETE ON check_resource_rollups TO %I',prefix || '_batch');
END $$;
-- +goose StatementEnd

-- +goose StatementBegin
CREATE FUNCTION apply_resource_rollup() RETURNS trigger LANGUAGE plpgsql SET search_path = pg_catalog AS $$
DECLARE
    bucket timestamptz := date_bin(interval '5 minutes',NEW.scheduled_at,'1970-01-01'::timestamptz);
BEGIN
    IF TG_OP='UPDATE' THEN
        UPDATE public.check_resource_rollups SET result_count=result_count-1,
            failure_count=failure_count-(NOT OLD.succeeded)::int, duration_sum_ms=duration_sum_ms-OLD.duration_ms::numeric
        WHERE organization_id=OLD.organization_id AND resource_id=OLD.resource_id AND check_id=OLD.check_id AND bucket_start=bucket;
    END IF;
    INSERT INTO public.check_resource_rollups AS r VALUES
        (NEW.organization_id,NEW.project_id,NEW.resource_id,NEW.check_id,bucket,1,(NOT NEW.succeeded)::int,NEW.duration_ms::numeric)
    ON CONFLICT (organization_id,check_id,resource_id,bucket_start) DO UPDATE SET
        result_count=r.result_count+1, failure_count=r.failure_count+EXCLUDED.failure_count,
        duration_sum_ms=r.duration_sum_ms+EXCLUDED.duration_sum_ms;
    RETURN NULL;
END $$;
-- +goose StatementEnd
CREATE TRIGGER apply_resource_rollup AFTER INSERT OR UPDATE ON check_results
    FOR EACH ROW EXECUTE FUNCTION apply_resource_rollup();

-- Historic buckets outside the guaranteed raw window retain their recorded attribution.
INSERT INTO check_resource_rollups SELECT * FROM check_rollups
WHERE bucket_start < date_trunc('hour',now()-interval '6 days');
INSERT INTO check_resource_rollups
SELECT organization_id,project_id,resource_id,check_id,
       date_bin(interval '5 minutes',scheduled_at,'1970-01-01'::timestamptz),
       count(*), count(*) FILTER (WHERE NOT succeeded), sum(duration_ms::numeric)
FROM check_results WHERE scheduled_at >= date_trunc('hour',now()-interval '6 days')
GROUP BY 1,2,3,4,5;

-- +goose Down
DROP TRIGGER apply_resource_rollup ON check_results;
DROP FUNCTION apply_resource_rollup();
DROP TABLE check_resource_rollups;
ALTER TABLE threshold_state DROP COLUMN resource_id, DROP COLUMN binding_version;
