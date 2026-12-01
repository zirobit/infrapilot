#!/usr/bin/env bash
# List the third-party images shipped in the local platform and notification acceptance fixture.
set -euo pipefail
cd "$(git rev-parse --show-toplevel)"
images() {
  go tool yq --yaml-fix-merge-anchor-to-spec -r '.services[] | .image' deploy/compose/docker-compose.yml
  helm template infrapilot-deps deploy/kind/deps |
    go tool yq -N -r '.. | select(kind == "map" and has("image")) | .image | select(kind == "scalar")'
  go tool yq -N -r 'select(.kind == "Deployment") | .spec.template.spec.containers[].image' tests/e2e/fixtures/m04-mail.yaml
  go tool yq -r '.postgres.image' tests/helm/conformance/values.yaml
}
inventory=$(mktemp)
trap 'rm -f "$inventory"' EXIT
images > "$inventory"
sort -u "$inventory"
