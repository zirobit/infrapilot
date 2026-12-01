#!/usr/bin/env bash
# Record the desired workload independently of health samples and Helm test success.
set -euo pipefail
action=${1:?operation required}
cluster=${2:?cluster required}
dir="$(git rev-parse --show-toplevel)/.local-state/prometheus"
install -d -m 0755 "$dir"
valid_name() { [[ "$1" =~ ^[a-z0-9][a-z0-9.-]*$ ]]; }
valid_name "$cluster" || exit 2
if [[ "$action" == remove-cluster ]]; then
  rm -f "$dir/${cluster}__"*.yaml
  exit
fi
namespace=${3:?namespace required}
release=${4:?release required}
valid_name "$namespace" && valid_name "$release" || exit 2
owner="${cluster}__${namespace}__${release}"
file="$dir/$owner.yaml"
case "$action" in
  add)
    service=${5:?telemetry service name required}
    valid_name "$service" || exit 2
    tmp=$(mktemp "$dir/.inventory.XXXXXX")
    trap 'rm -f "$tmp"' EXIT
    printf 'groups:\n  - name: expected-%s\n    rules:\n      - record: infrapilot_expected_service\n        expr: vector(1)\n        labels: {job: "%s", deployment: "%s"}\n' "$owner" "$service" "$owner" > "$tmp"
    chmod 0644 "$tmp"
    mv "$tmp" "$file" ;;
  remove) rm -f "$file" ;;
  *) exit 2 ;;
esac
