#!/usr/bin/env bash
# Scan both supported platforms before publishing. Retain the full reports locally.
set -euo pipefail
cd "$(git rev-parse --show-toplevel)"
out=".local-evidence/dependency-scans/$(date -u +%Y%m%dT%H%M%SZ)"
mkdir -p "$out"
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
scripts/dependency-images.sh > "$out/images.txt"
[[ -s "$out/images.txt" ]]
while IFS= read -r ref; do
  name=${ref##*/}
  name=${name%%:*}
  for arch in amd64 arm64; do
    report="$out/$name-$arch.json"
    scan=(trivy image --ignorefile /dev/null --ignore-unfixed=false --list-all-pkgs
      --severity "UNKNOWN,LOW,MEDIUM,HIGH,CRITICAL" --cache-backend memory
      --scanners vuln --format json --output "$report")
    case "$ref" in
      localhost/infrapilot-deps/*)
        archive="$tmp/image.tar"
        docker buildx build --platform "linux/$arch" --tag "$ref" \
          --output "type=docker,dest=$archive" "deploy/images/$name"
        "${scan[@]}" --input "$archive"
        python3 scripts/check-dependency-scan.py "$report" "$ref" "$arch" --archive "$archive"
        rm "$archive" ;;
      *@sha256:*)
        manifest=$(docker buildx imagetools inspect --raw "$ref" | jq -er --arg arch "$arch" \
          '[.manifests[] | select(.platform.os == "linux" and .platform.architecture == $arch)] |
           if length == 1 then .[0].digest else error("ambiguous native manifest") end')
        id=$(docker buildx imagetools inspect --raw "${ref%@*}@$manifest" | jq -er '.config.digest')
        [[ "$id" =~ ^sha256:[a-f0-9]{64}$ ]]
        "${scan[@]}" --image-src remote --platform "linux/$arch" "$ref"
        python3 scripts/check-dependency-scan.py "$report" "$ref" "$arch" "$id" ;;
      *) echo "Unsupported image reference $ref" >&2; exit 1 ;;
    esac
  done
done < "$out/images.txt"
printf 'Raw dependency scans: %s\n' "$out"
