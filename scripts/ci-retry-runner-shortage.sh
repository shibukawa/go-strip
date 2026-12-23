#!/bin/sh
# Reruns the jobs of a workflow run that GitHub cancelled because no runner
# could be acquired (cancelled without running a step), when those are the
# only jobs of the run that did not succeed. Used by .github/workflows/retry.yml.
# Usage: REPO=owner/repo RUN=<run id> ATTEMPT=<attempt> [DRY_RUN=1] scripts/ci-retry-runner-shortage.sh
set -e
jobs=$(gh api "repos/$REPO/actions/runs/$RUN/attempts/$ATTEMPT/jobs" --paginate \
	--jq '.jobs[] | select(.conclusion != "success" and .conclusion != "skipped") | "\(.conclusion)\t\(.steps | length)\t\(.name)"')
if [ -z "$jobs" ]; then
	echo "nothing failed"
	exit 0
fi
echo "$jobs"
if echo "$jobs" | awk -F'\t' '!($1 == "cancelled" && $2 == 0) { bad = 1 } END { exit !bad }'; then
	echo "a job failed for another reason: not rerunning"
	exit 0
fi
echo "only jobs without a runner: rerunning them (attempt $ATTEMPT)"
if [ -n "$DRY_RUN" ]; then
	exit 0
fi
gh run rerun "$RUN" --failed -R "$REPO"
