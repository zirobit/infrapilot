#!/usr/bin/env bash
set -euo pipefail

PSQL=(psql -v ON_ERROR_STOP=1 -X -q --username "$POSTGRES_USER")
"${PSQL[@]}" --dbname postgres -v pw="${INFRAPILOT_SERVICE_DB_PASSWORD:?}" <<'SQL'
SET log_min_error_statement = panic;
SET pg_stat_statements.track_utility = off;
SELECT 'CREATE ROLE streamprocessor_reader LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOBYPASSRLS'
  WHERE NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'streamprocessor_reader') \gexec
ALTER ROLE streamprocessor_reader PASSWORD :'pw';
ALTER ROLE streamprocessor_reader SET statement_timeout = '30s';
GRANT CONNECT ON DATABASE streamprocessor TO streamprocessor_reader;
SQL
"${PSQL[@]}" --dbname streamprocessor <<'SQL'
GRANT USAGE ON SCHEMA public TO streamprocessor_reader;
CREATE EXTENSION IF NOT EXISTS timescaledb;
SQL
