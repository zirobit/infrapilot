-- +goose Up
-- Historical profiles do not identify the workload that supplied their claims.
-- Leave this column empty until a verified gateway login attests the address.
ALTER TABLE users ADD COLUMN gateway_verified_email text;
-- +goose StatementBegin
DO $$
DECLARE
    app text := regexp_replace(current_user, '_migrator$', '_app');
BEGIN
    EXECUTE format('GRANT UPDATE (gateway_verified_email) ON users TO %I', app);
END $$;
-- +goose StatementEnd

-- +goose Down
ALTER TABLE users DROP COLUMN gateway_verified_email;
