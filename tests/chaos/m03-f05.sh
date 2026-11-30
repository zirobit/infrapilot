#!/usr/bin/env bash
# F05: kill one of three runner pods while all three hold slow TCP probe leases.
# The surviving pods must reclaim the dead pod's leases and commit one result per check.
set -euo pipefail

context="${KUBE_CONTEXT:-kind-infrapilot}"
services="${SERVICES_NAMESPACE:-infrapilot}"
deps="${DEPS_NAMESPACE:-infrapilot-deps}"
evidence="${CHAOS_EVIDENCE:-.local-evidence/M03/chaos}"
mkdir -p "$evidence"
psql=(kubectl --context "$context" -n "$deps" exec -i statefulset/postgres -- psql -X -v ON_ERROR_STOP=1 -qAt -U postgres -d checkrunner)

"${psql[@]}" <<'SQL'
BEGIN;
CREATE TEMP TABLE f05_orgs AS
SELECT n, md5('m03-f05-org-' || n)::uuid AS org,
       md5('m03-f05-project-' || n)::uuid AS project,
       md5('m03-f05-resource-' || n)::uuid AS resource
FROM generate_series(1, 50) AS n;
DELETE FROM check_result_outbox WHERE routing_key IN (
  SELECT o.org::text || '/' || md5('m03-f05-check-' || o.n || '-' || c.n)::uuid::text
  FROM f05_orgs o CROSS JOIN generate_series(1, 6) AS c(n)
);
DELETE FROM checks WHERE organization_id IN (SELECT org FROM f05_orgs);
DELETE FROM resource_projection WHERE organization_id IN (SELECT org FROM f05_orgs);
DELETE FROM check_organizations WHERE organization_id IN (SELECT org FROM f05_orgs);
INSERT INTO check_organizations (organization_id) SELECT org FROM f05_orgs;
UPDATE resource_partitions SET caught_up_at = now() WHERE kafka_partition = 0;
INSERT INTO resource_projection
  (organization_id, resource_id, project_id, kafka_partition, generation, revision, active)
SELECT o.org, o.resource, o.project, 0, p.generation, 1, true
FROM f05_orgs o CROSS JOIN resource_partitions p WHERE p.kafka_partition = 0;
INSERT INTO checks
  (id, organization_id, project_id, resource_id, kind, target, port,
   interval_seconds, timeout_seconds, enabled, next_run_at)
SELECT md5('m03-f05-check-' || o.n || '-' || c.n)::uuid,
       o.org, o.project, o.resource, 1, 'http://127.0.0.1/', 0, 300, 1, true, now() + interval '4 seconds'
FROM f05_orgs o CROSS JOIN generate_series(1, 6) AS c(n);
COMMIT;
SQL

# Block the result outbox insert while checks are claimed. The loopback target
# fails immediately at the SSRF guard, so this database lock keeps completions
# in flight without making external network calls. Release it right after kill.
fifo="$evidence/f05-lock-input"
rm -f "$fifo"
mkfifo "$fifo"
(printf 'BEGIN;\nLOCK TABLE check_result_outbox IN SHARE MODE;\n\\echo LOCKED\n'; cat "$fifo"; printf '\\q\n') |
  kubectl --context "$context" -n "$deps" exec -i statefulset/postgres -- \
    psql -X -v ON_ERROR_STOP=1 -qAt -U postgres -d checkrunner \
    >"$evidence/f05-lock.log" 2>&1 &
lock_pid=$!
trap 'kill "$lock_pid" 2>/dev/null || true; rm -f "$fifo"' EXIT
for attempt in {1..40}; do
  grep -q '^LOCKED$' "$evidence/f05-lock.log" && break
  sleep 0.1
done
grep -q '^LOCKED$' "$evidence/f05-lock.log" || { echo 'F05 outbox lock was not acquired' >&2; exit 1; }

owners=0
for attempt in {1..50}; do
  owners="$("${psql[@]}" -c "SELECT count(DISTINCT lease_owner) FROM checks WHERE organization_id IN (SELECT md5('m03-f05-org-' || n)::uuid FROM generate_series(1, 50) AS n) AND lease_until > now()")"
  [[ "$owners" == 3 ]] && break
  sleep 0.2
done
[[ "$owners" == 3 ]] || { echo "F05 expected all three pods to hold leases, saw $owners" >&2; exit 1; }
"${psql[@]}" -c "SELECT lease_owner, count(*) FROM checks WHERE organization_id IN (SELECT md5('m03-f05-org-' || n)::uuid FROM generate_series(1, 50) AS n) AND lease_until > now() GROUP BY lease_owner ORDER BY lease_owner" \
  >"$evidence/f05-leases-before.txt"

pod="$(kubectl --context "$context" -n "$services" get pods \
  -l app.kubernetes.io/name=check-runner,app.kubernetes.io/component=server \
  -o jsonpath='{.items[0].metadata.name}')"
kubectl --context "$context" -n "$services" delete "pod/$pod" --force --grace-period=0 --wait=false \
  >"$evidence/f05-pod-delete.txt"
# Force deletion removes the API object before kubelet has necessarily stopped
# the container. Keep the completion transaction blocked until that stop lands.
sleep 5
printf 'COMMIT;\n' >"$fifo"
wait "$lock_pid"
rm -f "$fifo"

completed=0
reclaimed=0
for attempt in {1..90}; do
  read -r completed reclaimed < <("${psql[@]}" -c "SELECT count(*) FILTER (WHERE last_observed_at IS NOT NULL), count(*) FILTER (WHERE lease_epoch >= 2) FROM checks WHERE organization_id IN (SELECT md5('m03-f05-org-' || n)::uuid FROM generate_series(1, 50) AS n)" | tr '|' ' ')
  [[ "$completed" == 300 && "$reclaimed" -gt 0 ]] && break
  sleep 1
done
[[ "$completed" == 300 && "$reclaimed" -gt 0 ]] || {
  echo "F05 recovery incomplete: completed=$completed reclaimed=$reclaimed" >&2; exit 1;
}

results="$("${psql[@]}" -c "SELECT count(*) FROM check_result_outbox o JOIN checks c ON o.routing_key = c.organization_id::text || '/' || c.id::text WHERE c.organization_id IN (SELECT md5('m03-f05-org-' || n)::uuid FROM generate_series(1, 50) AS n)")"
[[ "$results" == 300 ]] || { echo "F05 expected 300 effective results, saw $results" >&2; exit 1; }
kubectl --context "$context" -n "$services" rollout status deployment/check-runner --timeout=120s \
  >"$evidence/f05-rollout.txt"
printf 'F05 completed=%s reclaimed=%s effective_results=%s\n' "$completed" "$reclaimed" "$results" \
  | tee "$evidence/f05-result.txt"

"${psql[@]}" <<'SQL'
BEGIN;
DELETE FROM check_result_outbox WHERE routing_key IN (
  SELECT md5('m03-f05-org-' || o.n)::uuid::text || '/' ||
         md5('m03-f05-check-' || o.n || '-' || c.n)::uuid::text
  FROM generate_series(1, 50) AS o(n) CROSS JOIN generate_series(1, 6) AS c(n)
);
DELETE FROM checks WHERE organization_id IN
  (SELECT md5('m03-f05-org-' || n)::uuid FROM generate_series(1, 50) AS n);
DELETE FROM resource_projection WHERE organization_id IN
  (SELECT md5('m03-f05-org-' || n)::uuid FROM generate_series(1, 50) AS n);
DELETE FROM check_organizations WHERE organization_id IN
  (SELECT md5('m03-f05-org-' || n)::uuid FROM generate_series(1, 50) AS n);
COMMIT;
SQL
