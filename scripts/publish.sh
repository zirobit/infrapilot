#!/usr/bin/env bash
# Publish a finished milestone to GitHub. The ONLY sanctioned way to push in this repo.
# Usage: scripts/publish.sh MXX [--repair] or scripts/publish.sh M04 --repair.{2,3}
set -euo pipefail

ms="${1:-}"

fail() { echo "publish: $*" >&2; exit 1; }

usage="usage: scripts/publish.sh MXX [--repair] or scripts/publish.sh M04 --repair.2|--repair.3"
[[ "$ms" =~ ^M[0-9]{2}$ ]] || fail "$usage"
repair_number=0
[[ $# -le 2 ]] || fail "$usage"
case "${2-}" in
  "") ;;
  --repair) repair_number=1 ;;
  --repair.2|--repair.3) [[ "$ms" == M04 ]] || fail "$usage"; repair_number="${2#--repair.}" ;;
  *) fail "$usage" ;;
esac
cd "$(git rev-parse --show-toplevel)"
nn="${ms#M}"
base_tag="milestone/${ms}"
tag="$base_tag"
tag_message="InfraPilot ${ms} complete"

# 1. Right branch and remote
[[ "$(git rev-parse --abbrev-ref HEAD)" == "main" ]] || fail "must be on branch main"
# Validate push URLs as well as the fetch URL. A renamed repository is accepted
# only while GitHub resolves its historical path to the configured project.
check_origin() {
  local slug canonical
  case "$1" in
    git@github.com:*) slug="${1#git@github.com:}" ;;
    https://github.com/*) slug="${1#https://github.com/}" ;;
    ssh://git@github.com/*) slug="${1#ssh://git@github.com/}" ;;
    *) fail "origin must refer to the InfraPilot GitHub repository" ;;
  esac
  case "${slug%.git}" in
    zirobit/infrapilot) ;;
    bytepharaoh/infrapilot)
      canonical=$(gh api repos/bytepharaoh/infrapilot --jq .full_name) || fail "cannot resolve the renamed repository"
      [[ "$canonical" == zirobit/infrapilot ]] || fail "historical repository path has a different owner" ;;
    *) fail "origin must refer to zirobit/infrapilot" ;;
  esac
}
url=$(git remote get-url origin) || fail "origin is missing"
check_origin "$url"
push_urls=$(git remote get-url --push --all origin) || fail "cannot read push destination"
while IFS= read -r push_url; do check_origin "$push_url"; done <<< "$push_urls"

# 2. Clean tree, nothing local-only tracked
[[ -z "$(git status --porcelain)" ]] || fail "working tree not clean — commit or discard changes first"
if [[ -n "$(git ls-files -- '.local-*')" ]]; then
  fail "local-only files are tracked — remove them from the index"
fi
for d in .local-reports .local-reviews .local-evidence .local-state; do
  git check-ignore -q "$d/probe" || fail "$d/ is not git-ignored"
done
if git ls-files | grep -E '(^|/)\.env(\..+)?$' | grep -v '\.env\.example$' >/dev/null; then
  fail ".env file is tracked"
fi

# 3. Milestone really closed
grep -Eq "^## ${ms} .*status: done" docs/roadmap.md || fail "${ms} is not marked 'status: done' in docs/roadmap.md"
[[ -f ".local-reports/milestone-${nn}-report.md" ]] || fail "missing .local-reports/milestone-${nn}-report.md"

# Every repair must fast-forward the previous published milestone tag.
if (( repair_number )); then
  predecessor="$base_tag"
  if (( repair_number > 1 )); then predecessor="$base_tag-repair.$((repair_number - 1))"; fi
  tag="${base_tag}-repair.${repair_number}"
  tag_message="InfraPilot ${ms} repair ${repair_number}"
  predecessor_ref="refs/tags/$predecessor"
  repair_ref="refs/tags/$tag"
  local_predecessor=$(git rev-parse -q --verify "$predecessor_ref") || fail "missing local tag $predecessor"
  refs=$(git ls-remote --refs origin refs/heads/main "$predecessor_ref" "$repair_ref") ||
    fail "could not verify published refs"
  remote_predecessor=$(awk -v ref="$predecessor_ref" '$2 == ref {print $1}' <<< "$refs")
  remote_main=$(awk '$2 == "refs/heads/main" {print $1}' <<< "$refs")
  remote_repair=$(awk -v ref="$repair_ref" '$2 == ref {print $1}' <<< "$refs")
  [[ "$remote_predecessor" == "$local_predecessor" ]] || fail "local $predecessor differs from GitHub"
  [[ -z "$remote_repair" ]] || fail "repair tag $tag is already published"
  published=$(git rev-parse "${predecessor_ref}^{commit}")
  [[ "$remote_main" == "$published" ]] || fail "remote main is not at $predecessor"
  [[ "$(git rev-parse HEAD)" != "$published" ]] || fail "repair needs a new commit"
  git merge-base --is-ancestor "$published" HEAD || fail "repair must fast-forward $predecessor"
fi

# 4. Secrets scan over the full history
command -v gitleaks >/dev/null || fail "gitleaks not installed (add it to 'make bootstrap')"
if gitleaks git --help >/dev/null 2>&1; then
  gitleaks git --log-opts=--all --redact --no-banner . || fail "gitleaks found secrets"
else
  gitleaks detect --log-opts=--all --redact --no-banner || fail "gitleaks found secrets"
fi

# 5. Full verification
make audit-dependencies || fail "dependency image audit failed"
make verify || fail "make verify failed"

# 6. Tag and push (never force)
if git rev-parse -q --verify "refs/tags/${tag}" >/dev/null; then
  [[ "$(git rev-list -n1 "$tag")" == "$(git rev-parse HEAD)" ]] || fail "tag ${tag} already exists on another commit"
else
  git tag -a "$tag" -m "$tag_message"
fi

git push --atomic origin refs/heads/main "refs/tags/$tag"
echo "publish: ${ms} pushed to ${url} (main + ${tag})"
