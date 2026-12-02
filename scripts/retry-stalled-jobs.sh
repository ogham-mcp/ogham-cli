#!/usr/bin/env bash
# Re-run a workflow run's failed jobs once, but only if every unsuccessful
# job is a runner stall: cancelled with zero recorded steps (TBU-309).
#
# Usage: REPO=owner/name RUN_ID=123 [DRY_RUN=1] scripts/retry-stalled-jobs.sh
# Reads attempt 1 explicitly, so a later attempt can never trigger another.
set -euo pipefail

: "${REPO:?REPO is required}" "${RUN_ID:?RUN_ID is required}"

jobs=$(gh api "repos/${REPO}/actions/runs/${RUN_ID}/attempts/1/jobs?per_page=100")

# The classification is a pure function of the jobs JSON, kept in one jq
# program so it can be checked against recorded runs without the API.
read -r stalled real <<<"$(jq -r '
  [.jobs[] | select(.conclusion != "success" and .conclusion != "skipped" and .conclusion != null)] as $bad
  | [$bad[] | select(.conclusion == "cancelled" and ((.steps // []) | length) == 0)] as $stalled
  | "\($stalled | length) \(($bad | length) - ($stalled | length))"
' <<<"$jobs")"

echo "run ${RUN_ID}: ${stalled} stalled job(s), ${real} other unsuccessful job(s)"
jq -r '.jobs[] | select(.conclusion == "cancelled" and ((.steps // []) | length) == 0)
       | "  stalled: \(.name) \(.started_at) -> \(.completed_at)"' <<<"$jobs"

if [[ "$stalled" -eq 0 ]]; then
  echo "nothing stalled; leaving the run alone"
  exit 0
fi
if [[ "$real" -gt 0 ]]; then
  echo "a job ran and failed; not retrying, that result stands"
  exit 0
fi

if [[ -n "${DRY_RUN:-}" ]]; then
  echo "DRY_RUN: would POST rerun-failed-jobs for run ${RUN_ID}"
  exit 0
fi
gh api -X POST "repos/${REPO}/actions/runs/${RUN_ID}/rerun-failed-jobs"
echo "re-run requested for the failed jobs of run ${RUN_ID}"
