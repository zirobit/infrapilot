#!/usr/bin/env bash
set -euo pipefail
cd "$(git rev-parse --show-toplevel)"
cluster=${1:?kind cluster required}
shift
scripts/build-dependency-images.sh "$@"
refs=()
for service in "$@"; do
  ref=$(service="$service" go tool yq --yaml-fix-merge-anchor-to-spec -er '.services[strenv(service)].image' deploy/compose/docker-compose.yml)
  if [[ "$ref" == localhost/infrapilot-deps/* ]]; then refs+=("$ref"); fi
done
if (( ${#refs[@]} )); then go tool kind load docker-image --name "$cluster" "${refs[@]}"; fi
