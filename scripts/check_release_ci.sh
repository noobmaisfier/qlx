#!/usr/bin/env bash
# Verifies that GitHub Actions CI passed (status=completed, conclusion=success)
# on a commit of origin/main before tagging or releasing.
#
#   scripts/check_release_ci.sh [--wait] [REF_OR_SHA]
set -euo pipefail
cd "$(dirname "$0")/.."

wait_ci=0
ref="HEAD"
for arg in "$@"; do
  case "$arg" in
    --wait) wait_ci=1 ;;
    -h|--help)
      echo "usage: $0 [--wait] [REF_OR_SHA]"
      exit 0
      ;;
    *) ref="$arg" ;;
  esac
done

command -v gh >/dev/null 2>&1 || { echo "check_release_ci: gh CLI is required" >&2; exit 2; }
gh auth status >/dev/null 2>&1 || { echo "check_release_ci: run 'gh auth login' or set GH_TOKEN" >&2; exit 2; }

sha="$(git rev-parse --verify "${ref}^{commit}")"
git fetch origin main --quiet
if ! git merge-base --is-ancestor "$sha" origin/main; then
  echo "check_release_ci: $sha ($ref) is not on origin/main; push to main first" >&2
  exit 1
fi

lookup_ci() {
  gh run list --workflow ci.yml --commit "$sha" --limit 1 \
    --json databaseId,status,conclusion,url \
    --jq 'if length == 0 then "" else .[0] | "\(.databaseId)\t\(.status)\t\(.conclusion // "")\t\(.url)" end'
}

row="$(lookup_ci)"
if [ "$wait_ci" = 1 ] && [ -z "$row" ]; then
  for _ in $(seq 1 12); do
    sleep 5
    row="$(lookup_ci)"
    [ -n "$row" ] && break
  done
fi

if [ -z "$row" ]; then
  echo "check_release_ci: no ci.yml workflow run found for $sha; push and let CI finish first" >&2
  exit 1
fi

IFS=$'\t' read -r run_id status conclusion url <<<"$row"

if [ "$status" != "completed" ]; then
  if [ "$wait_ci" = 1 ]; then
    echo "check_release_ci: waiting for ci run $run_id ($url)..."
    gh run watch "$run_id" --exit-status
    row="$(lookup_ci)"
    IFS=$'\t' read -r run_id status conclusion url <<<"$row"
  else
    echo "check_release_ci: ci run $run_id for $sha is $status (re-run with --wait): $url" >&2
    exit 1
  fi
fi

if [ "$status" != "completed" ] || [ "$conclusion" != "success" ]; then
  echo "check_release_ci: ci run $run_id for $sha finished with status=$status conclusion=$conclusion ($url)" >&2
  exit 1
fi

bad_jobs="$(gh run view "$run_id" --json jobs --jq '[.jobs[] | select(.conclusion != "success") | "\(.name)=\(.conclusion)"] | join(", ")')"
if [ -n "$bad_jobs" ]; then
  echo "check_release_ci: non-green jobs in ci run $run_id: $bad_jobs ($url)" >&2
  exit 1
fi

echo "check_release_ci: ci run $run_id passed for $sha ($url)"
