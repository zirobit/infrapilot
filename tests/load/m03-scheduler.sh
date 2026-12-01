#!/usr/bin/env bash
# Reproducible 10,000-check scheduler load on the local kind cluster. Synthetic
# targets are loopback addresses, which the application must reject before dial.
set -euo pipefail

mode="${1:-}"
case "$mode" in seed|stats|results|cleanup) ;; *) echo 'usage: m03-scheduler.sh {seed|stats|results|cleanup}' >&2; exit 2 ;; esac

context="${KUBE_CONTEXT:-kind-infrapilot}"
namespace="${DEPS_NAMESPACE:-infrapilot-deps}"
psql=(kubectl --context "$context" -n "$namespace" exec -i statefulset/postgres -- psql -X -v ON_ERROR_STOP=1 -qAt -U postgres -d checkrunner)

case "$mode" in
  seed)
    "${psql[@]}" <<'SQL'
BEGIN;
CREATE TEMP TABLE load_orgs AS
SELECT n, md5('m03-load-org-' || n)::uuid AS org,
       md5('m03-load-project-' || n)::uuid AS project,
       md5('m03-load-resource-' || n)::uuid AS resource
FROM generate_series(1, 100) AS n;
INSERT INTO check_organizations (organization_id)
SELECT org FROM load_orgs ON CONFLICT DO NOTHING;
UPDATE resource_partitions SET caught_up_at = now() WHERE kafka_partition = 0;
INSERT INTO resource_projection
    (organization_id, resource_id, project_id, kafka_partition, generation, revision, active)
SELECT o.org, o.resource, o.project, 0, p.generation, 1, true
FROM load_orgs o CROSS JOIN resource_partitions p
WHERE p.kafka_partition = 0 ON CONFLICT DO NOTHING;
COPY (WITH inserted AS (INSERT INTO checks
    (id, organization_id, project_id, resource_id, kind, target, port,
     interval_seconds, timeout_seconds, enabled, next_run_at)
SELECT gen_random_uuid(),
       o.org, o.project, o.resource, 1, 'http://127.0.0.1/', 0,
       30, 1, true, now() + ((c.n - 1) % 30) * interval '1 second'
         + ((c.n * 37 + o.n * 11) % 1000) * interval '1 millisecond'
FROM load_orgs o CROSS JOIN generate_series(1, 100) AS c(n)
RETURNING id,next_run_at)
SELECT id,to_char(next_run_at AT TIME ZONE 'UTC','YYYY-MM-DD"T"HH24:MI:SS.US"Z"') FROM inserted
) TO STDOUT WITH (FORMAT CSV);
COMMIT;
SQL
    ;;
  stats)
    "${psql[@]}" <<'SQL'
SELECT 'checks=' || count(*) || ' organizations=' || count(DISTINCT organization_id) ||
       ' completed=' || count(last_observed_at) || ' active_leases=' || count(lease_owner)
FROM checks WHERE organization_id IN
    (SELECT md5('m03-load-org-' || n)::uuid FROM generate_series(1,100) AS n);
SQL
    ;;
  results)
    query="COPY (
    SELECT c.id,encode(o.payload,'hex') FROM checks c JOIN check_result_outbox o
        ON o.routing_key=c.organization_id::text || '/' || c.id::text
    WHERE c.organization_id IN
        (SELECT md5('m03-load-org-' || n)::uuid FROM generate_series(1,100) AS n)
) TO STDOUT WITH (FORMAT CSV)"
    # Validate the entire exec stream before exposing CSV to the measurement.
    # Only the read-only export is retried. Probe timestamps are stored in the outbox.
    archive=$(mktemp)
    trap 'rm -f "$archive"' EXIT
    for attempt in 1 2 3; do
      # shellcheck disable=SC2016 # The pod's shell receives the SQL as its first argument.
      if kubectl --context "$context" -n "$namespace" --request-timeout=60s exec statefulset/postgres -- \
          sh -ec 'set -o pipefail; psql -X -v ON_ERROR_STOP=1 -qAt -U postgres -d checkrunner -c "$1" | gzip -c' \
          sh "$query" >"$archive" && gzip -t "$archive"; then
        gzip -dc "$archive"
        exit 0
      fi
      echo "Incomplete scheduler result export (attempt $attempt of 3)" >&2
    done
    exit 1
    ;;
  cleanup)
    "${psql[@]}" <<'SQL'
BEGIN;
DELETE FROM check_result_outbox WHERE split_part(routing_key,'/',1) IN (
    SELECT md5('m03-load-org-' || n)::uuid::text FROM generate_series(1,100) AS n
);
DELETE FROM checks WHERE organization_id IN
  (SELECT md5('m03-load-org-' || n)::uuid FROM generate_series(1, 100) AS n);
DELETE FROM resource_projection WHERE organization_id IN
  (SELECT md5('m03-load-org-' || n)::uuid FROM generate_series(1, 100) AS n);
DELETE FROM check_organizations WHERE organization_id IN
  (SELECT md5('m03-load-org-' || n)::uuid FROM generate_series(1, 100) AS n);
COMMIT;
SQL
    ;;
esac
