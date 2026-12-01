#!/usr/bin/env bash
# Secret-backed environment variables take effect when the pod is replaced.
set -euo pipefail
k=(kubectl --context "${1:?kind context required}" -n "${2:?namespace required}")
for service in control-plane check-runner stream-processor query-service incident-engine notification-service; do
  deployment=$("${k[@]}" get deployment "$service" --ignore-not-found -o name)
  [[ -n "$deployment" ]] || continue
  secret="$service-db"
  if [[ "$service" == query-service ]]; then secret=stream-processor-db; fi
  version=$("${k[@]}" get secret "$secret" -o jsonpath='{.metadata.resourceVersion}')
  "${k[@]}" patch "$deployment" --type merge -p \
    "{\"spec\":{\"template\":{\"metadata\":{\"annotations\":{\"infrapilot.io/db-secret-version\":\"$version\"}}}}}" >/dev/null
  "${k[@]}" rollout status "$deployment" --timeout=300s
done
