#!/usr/bin/env bash
# Run inside the server container. Only the application database and the vendor's bootstrap databases are managed.
set -euo pipefail
application=${1:-${POSTGRES_DB:?}}
psql=(psql --no-password -XAt -v ON_ERROR_STOP=1 --username "${POSTGRES_USER:?}")
export PGCONNECT_TIMEOUT=5
databases=("$application")
for db in postgres template1; do
  if [[ "$db" != "$application" ]]; then databases+=("$db"); fi
done

for db in "${databases[@]}"; do
  # Catalog inspection must work before the old extension library can be loaded.
  versions=$(PGOPTIONS='-c timescaledb.disable_load=on' "${psql[@]}" --dbname "$db" -F ' ' -c "
    SELECT installed_version, default_version,
           string_to_array(installed_version, '.')::int[] <= string_to_array(default_version, '.')::int[]
      FROM pg_available_extensions WHERE name = 'timescaledb' AND installed_version IS NOT NULL")
  if [[ -z "$versions" && "$db" != "$application" ]]; then continue; fi
  read -r installed target can_upgrade <<< "$versions"
  if [[ -z "$installed" || "$can_upgrade" != t ]]; then
    echo "Missing extension or unsupported TimescaleDB downgrade in $db" >&2
    exit 1
  fi
  if [[ "$installed" != "$target" ]]; then
    # TimescaleDB requires ALTER EXTENSION to be the first SQL statement on a fresh connection.
    "${psql[@]}" --dbname "$db" -c 'ALTER EXTENSION timescaledb UPDATE'
  fi
  actual=$("${psql[@]}" --dbname "$db" -c "SELECT extversion FROM pg_extension WHERE extname = 'timescaledb'")
  [[ "$actual" == "$target" ]] || { echo "TimescaleDB upgrade verification failed in $db" >&2; exit 1; }
  echo "TimescaleDB $actual ready in $db"
done
