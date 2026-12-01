#!/usr/bin/env bash
set -euo pipefail

PSQL=(psql -v ON_ERROR_STOP=1 -X -q --username "$POSTGRES_USER")
reader_password=$(<"${INFRAPILOT_DB_ROLE_DIR:?}/streamprocessor_reader")
export reader_password
"${PSQL[@]}" --dbname postgres <<'SQL'
SET log_min_error_statement = panic;
SET log_statement = 'none';
SET log_min_duration_statement = -1;
SET log_min_duration_sample = -1;
SET log_transaction_sample_rate = 0;
SET log_duration = off;
SET pg_stat_statements.track_utility = off;
SELECT 'CREATE ROLE streamprocessor_reader LOGIN NOSUPERUSER NOCREATEDB NOCREATEROLE NOBYPASSRLS'
  WHERE NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = 'streamprocessor_reader') \gexec
\getenv pw reader_password
ALTER ROLE streamprocessor_reader PASSWORD :'pw';
ALTER ROLE streamprocessor_reader SET statement_timeout = '30s';
GRANT CONNECT ON DATABASE streamprocessor TO streamprocessor_reader;
SQL
"${PSQL[@]}" --dbname streamprocessor <<'SQL'
GRANT USAGE ON SCHEMA public TO streamprocessor_reader;
CREATE EXTENSION IF NOT EXISTS timescaledb;
SQL
