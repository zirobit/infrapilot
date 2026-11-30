#!/usr/bin/env bash
# F07: hold the check-results write lock while the 10k-check scheduler runs.
# The consumer must pause a partition, report lag, and recover without an OOM restart.
set -euo pipefail

context="${KUBE_CONTEXT:-kind-infrapilot}"
services="${SERVICES_NAMESPACE:-infrapilot}"
deps="${DEPS_NAMESPACE:-infrapilot-deps}"
evidence="${LOAD_EVIDENCE:-.local-evidence/M03/load}"
mkdir -p "$evidence"

pods=( $(kubectl --context "$context" -n "$services" get pods \
    -l app.kubernetes.io/name=stream-processor,app.kubernetes.io/component=server \
    -o jsonpath='{range .items[*]}{.metadata.name}{" "}{end}') )
[[ ${#pods[@]} -eq 2 ]] || { echo 'expected two stream processor replicas' >&2; exit 1; }
kubectl --context "$context" -n "$services" get pods "${pods[@]}" -o json >"$evidence/f07-pods-before.json"

kubectl --context "$context" -n "$deps" exec statefulset/timescaledb -- \
    psql -X -v ON_ERROR_STOP=1 -q -U postgres -d streamprocessor \
      -c "BEGIN; LOCK TABLE check_results IN ACCESS EXCLUSIVE MODE; SELECT pg_sleep(65); COMMIT;" \
      >"$evidence/f07-lock.log" 2>&1 &
lock_pid=$!
forward_pid=''
cleanup() {
  if [[ -n "$forward_pid" ]]; then kill "$forward_pid" 2>/dev/null || true; fi
  if kill -0 "$lock_pid" 2>/dev/null; then
    kill "$lock_pid" 2>/dev/null || true
    # Terminating kubectl exec closes the psql session and releases the lock.
    wait "$lock_pid" 2>/dev/null || true
  fi
}
trap cleanup EXIT

found_pause=0
found_lag=0
for attempt in {1..20}; do
  sleep 3
  for pod in "${pods[@]}"; do
    kubectl --context "$context" -n "$services" port-forward "pod/$pod" 18082:8081 --address 127.0.0.1 \
      >"$evidence/f07-forward.log" 2>&1 &
    forward_pid=$!
    sleep 1
    curl -fsS --max-time 3 http://127.0.0.1:18082/metrics >"$evidence/f07-${pod}-metrics.txt" || true
    kill "$forward_pid" 2>/dev/null || true
    wait "$forward_pid" 2>/dev/null || true
    forward_pid=''
    if grep -Eq '^stream_processor_consumer_partition_paused\{[^}]+\} 1$' "$evidence/f07-${pod}-metrics.txt"; then
      found_pause=1
    fi
    if awk '/^stream_processor_consumer_lag\{/ && $NF > 0 {found=1} END {exit !found}' "$evidence/f07-${pod}-metrics.txt"; then
      found_lag=1
    fi
  done
  if [[ $found_pause == 1 && $found_lag == 1 ]]; then break; fi
done

wait "$lock_pid"
kubectl --context "$context" -n "$services" get pods "${pods[@]}" -o json >"$evidence/f07-pods-after.json"
python3 - "$evidence/f07-pods-before.json" "$evidence/f07-pods-after.json" <<'PY'
import json
import sys

with open(sys.argv[1], encoding="utf-8") as source:
    before = {p["metadata"]["name"]: p for p in json.load(source)["items"]}
with open(sys.argv[2], encoding="utf-8") as source:
    after = {p["metadata"]["name"]: p for p in json.load(source)["items"]}
for name, prior in before.items():
    current = after[name]
    assert current["status"]["phase"] == "Running", name
    assert current["status"]["containerStatuses"][0]["restartCount"] == prior["status"]["containerStatuses"][0]["restartCount"], name
print("F07 stream processor replicas remained running without OOM/restarts")
PY
[[ $found_pause == 1 && $found_lag == 1 ]] || { echo "F07 pause=$found_pause lag=$found_lag" >&2; exit 1; }
echo 'F07 paused partition and positive lag observed during TimescaleDB write lock'
