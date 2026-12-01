#!/usr/bin/env bash
# Lint the library chart through its reference consumer and validate rendered manifests with kubeconform.
set -euo pipefail
cd "$(git rev-parse --show-toplevel)"
K8S_VERSION="${K8S_VERSION:-1.34.0}"
helm lint deploy/helm/infrapilot-lib
helm dependency update tests/helm/conformance >/dev/null
helm lint --strict tests/helm/conformance
helm template conformance tests/helm/conformance --namespace infrapilot-test --api-versions monitoring.coreos.com/v1 |
  go tool kubeconform -strict -summary -kubernetes-version "$K8S_VERSION" \
    -schema-location default \
    -schema-location 'https://raw.githubusercontent.com/datreeio/CRDs-catalog/main/{{.Group}}/{{.ResourceKind}}_{{.ResourceAPIVersion}}.json'
helm lint --strict deploy/kind/deps
helm template infrapilot-deps deploy/kind/deps --namespace infrapilot-deps |
  go tool kubeconform -strict -summary -kubernetes-version "$K8S_VERSION"
helm template infrapilot-deps deploy/kind/deps --namespace infrapilot-deps |
  go tool yq -N -o json -I 0 'select(.kind == "Secret")' |
  python3 tests/helm/check-kind-credentials.py
# Service charts: strict lint and schema validation as a production render. Each chart's ci/prod-values.yaml names a
# representative egress rule per dependency (the library refuses staging/prod renders without them); telemetry
# egress is added the way environments add it (extraRules).
otlp=(--set 'networkPolicy.egress.extraRules[0].to[0].ipBlock.cidr=10.0.0.0/8' --set 'networkPolicy.egress.extraRules[0].ports[0].port=4317')
for chart in deploy/helm/*/; do
  name="$(basename "$chart")"
  [[ "$name" == infrapilot-lib ]] && continue
  helm dependency update "$chart" >/dev/null
  helm lint --strict "$chart" -f "$chart/ci/prod-values.yaml" "${otlp[@]}"
  helm template "$name" "$chart" --namespace infrapilot -f "$chart/ci/prod-values.yaml" "${otlp[@]}" \
    --api-versions monitoring.coreos.com/v1 --api-versions cert-manager.io/v1 |
    go tool kubeconform -strict -summary -kubernetes-version "$K8S_VERSION" \
      -schema-location default \
      -schema-location 'https://raw.githubusercontent.com/datreeio/CRDs-catalog/main/{{.Group}}/{{.ResourceKind}}_{{.ResourceAPIVersion}}.json'
done

# A private CA must also be available on the pre-install and batch code paths.
helm template control-plane deploy/helm/control-plane -f deploy/kind/values/control-plane.yaml \
  -f tests/helm/db-ca-values.yaml |
  go tool yq -N -o json -I 0 'select(.kind == "Deployment" or .kind == "Job" or .kind == "CronJob")' |
  python3 -c '
import json, sys
kinds = set()
for workload in map(json.loads, sys.stdin):
    kind = workload["kind"]
    pod = workload["spec"]
    if kind == "CronJob":
        pod = pod["jobTemplate"]["spec"]
    pod = pod["template"]["spec"]
    assert any(v.get("configMap", {}).get("name") == "database-trust" for v in pod["volumes"]), kind
    assert any(v.get("name") == "database-ca" and v.get("readOnly") for v in pod["containers"][0]["volumeMounts"]), kind
    kinds.add(kind)
assert kinds == {"Deployment", "Job", "CronJob"}, kinds'

echo "helm-check: ok"
