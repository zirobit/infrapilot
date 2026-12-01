#!/usr/bin/env bash
# Build the locally maintained dependency recipes for the host architecture.
# Ordinary vendor images are already pinned by digest and can be pulled directly.
set -euo pipefail
cd "$(git rev-parse --show-toplevel)"
for service in "$@"; do
  [[ "$service" =~ ^[a-z][a-z0-9-]*$ ]] || exit 2
  ref=$(service="$service" go tool yq --yaml-fix-merge-anchor-to-spec -er '.services[strenv(service)].image' deploy/compose/docker-compose.yml)
  case "$ref" in
    localhost/infrapilot-deps/*)
      if [[ ${PREBUILT_DEPENDENCY_IMAGES:-0} == 1 ]]; then
        docker image inspect "$ref" >/dev/null
      else
        docker build --tag "$ref" "deploy/images/$service"
      fi
      ;;
    *@sha256:*) ;; # No local recipe.
    *) echo "Dependency $service needs a pinned source or a maintained recipe" >&2; exit 1 ;;
  esac
done
