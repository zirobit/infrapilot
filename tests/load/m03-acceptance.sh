#!/usr/bin/env bash
# M03 kind acceptance: scheduler drift at 10k checks and F07 write backpressure.
set -euo pipefail

root="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
evidence="${LOAD_EVIDENCE:-$root/.local-evidence/M03/load}"
context="${KUBE_CONTEXT:-kind-infrapilot}"
services="${SERVICES_NAMESPACE:-infrapilot}"
mkdir -p "$evidence"
evidence="$(cd "$evidence" && pwd)"

slow_pid=''
cleanup() {
  if [[ -n "$slow_pid" ]]; then
    wait "$slow_pid" 2>/dev/null || true
  fi
  "$root/tests/load/m03-scheduler.sh" cleanup
}
trap cleanup EXIT

"$root/tests/load/m03-scheduler.sh" cleanup
python3 "$root/tests/load/m03-scheduler-metrics.py" capture "$evidence/before.json" \
  --context "$context" --namespace "$services"
"$root/tests/load/m03-scheduler.sh" seed >"$evidence/seeded-checks.csv"
LOAD_EVIDENCE="$evidence" "$root/tests/load/m03-timescale-slow.sh" >"$evidence/f07-result.txt" 2>&1 &
slow_pid=$!
sleep 45
"$root/tests/load/m03-scheduler.sh" results |
  (cd "$root/tests" && go run ./load/firststarts "$evidence/seeded-checks.csv") |
  tee "$evidence/first-starts.json"
python3 "$root/tests/load/m03-scheduler-metrics.py" capture "$evidence/after.json" \
  --context "$context" --namespace "$services"
python3 "$root/tests/load/m03-scheduler-metrics.py" compare \
  "$evidence/before.json" "$evidence/after.json" | tee "$evidence/drift-result.json"
wait "$slow_pid"
slow_pid=''
cat "$evidence/f07-result.txt"
grep -qx 'F07 stream processor replicas remained running without OOM/restarts' "$evidence/f07-result.txt"
grep -qx 'F07 paused partition and positive lag observed during TimescaleDB write lock' "$evidence/f07-result.txt"
