-- +goose Up
ALTER TABLE delivery_attempts DROP CONSTRAINT delivery_attempts_status_check;
ALTER TABLE delivery_attempts ADD CONSTRAINT delivery_attempts_status_check
 CHECK (status IN ('pending','sent','rejected','superseded'));
CREATE INDEX delivery_channel_order ON delivery_attempts(organization_id,incident_id,channel_id,revision DESC);

-- +goose Down
DROP INDEX delivery_channel_order;
UPDATE delivery_attempts SET status='rejected' WHERE status='superseded';
ALTER TABLE delivery_attempts DROP CONSTRAINT delivery_attempts_status_check;
ALTER TABLE delivery_attempts ADD CONSTRAINT delivery_attempts_status_check CHECK (status IN ('pending','sent','rejected'));
