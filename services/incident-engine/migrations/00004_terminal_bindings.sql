-- +goose Up
ALTER TABLE incident_checks ADD COLUMN deleted boolean NOT NULL DEFAULT false CHECK (NOT deleted OR NOT active);
CREATE INDEX incident_check_verify ON incident_checks(coalesce(authoritative_at,changed_at),organization_id,check_id) WHERE NOT deleted;
CREATE INDEX incident_check_deleted ON incident_checks(changed_at,organization_id,check_id) WHERE deleted;
-- +goose Down
DROP INDEX incident_check_deleted;
DROP INDEX incident_check_verify;
ALTER TABLE incident_checks DROP COLUMN deleted;
