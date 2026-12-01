#!/usr/bin/env bash
# Compare against the last published contracts without cloning the local Git directory.
set -euo pipefail
cd "$(git rev-parse --show-toplevel)"
against="${BUF_AGAINST:-}"
if [[ -z "$against" ]]; then
  ref=HEAD
  if git rev-parse --verify -q origin/main >/dev/null; then ref=origin/main; fi
elif [[ "$against" == .git#ref=*,subdir=contracts ]]; then
  ref="${against#.git#ref=}"
  ref="${ref%,subdir=contracts}"
else
  cd contracts
  exec go tool buf breaking --against "$against"
fi
commit=$(git rev-parse --verify "${ref}^{commit}")
if ! git cat-file -e "${commit}:contracts/buf.yaml" 2>/dev/null; then
  echo "buf breaking: no contracts/buf.yaml at $ref"
  exit 0
fi
baseline=$(mktemp -d)
trap 'rm -rf "$baseline"' EXIT
git archive "$commit" contracts | tar -xf - -C "$baseline"
cd contracts
go tool buf breaking --against "$baseline/contracts"
