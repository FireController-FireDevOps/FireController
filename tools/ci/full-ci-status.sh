#!/usr/bin/env bash
# Report on the PR head whether its full checks ran (README.md#full-ci-for-the-first-prs-of-a-stack).
# FireController reads the pending report of a light run, and reruns that run
# in full once reviews close and the PR is near the front of its stack.
set -euo pipefail

[[ "$GITHUB_SHA" =~ ^[0-9a-f]{40}$ && "$PR_HEAD" =~ ^[0-9a-f]{40}$ ]]
context='Full CI'
merge="merge $GITHUB_SHA"

if [[ "$DOCS_ONLY" == true || "$RACE_MODE" == full ]]; then
    case "$JOB_STATUS" in
        success) state=success; text="Full checks passed on $merge" ;;
        failure) state=failure; text="Full checks failed on $merge" ;;
        *) exit 0 ;; # A cancelled run has no verdict.
    esac
elif [[ "$RACE_MODE" == light && "$JOB_STATUS" == success && "$STACK_PR" == true ]]; then
    state=pending
    text="Quick checks passed on $merge; full checks still to run"
    # Two events can test one merge at once. Keep a full verdict on it. If
    # GitHub never answers, still report pending: a verdict is rarely there
    # yet, and without a report the PR would never get its full run.
    latest=""
    for pause in 2 5 0; do
        if latest="$(timeout 20s gh api "repos/$GH_REPO/commits/$PR_HEAD/statuses?per_page=100" \
            --jq "[.[] | select(.context == \"$context\")][0] | \"\(.state) \(.description)\"")"; then break; fi
        latest=""
        sleep "$pause"
    done
    if [[ "$latest" != pending* && "$latest" == *"$merge"* ]]; then exit 0; fi
else
    exit 0 # Failed quick checks need a fix first.
fi

for pause in 2 5 0; do
    if timeout 20s gh api -X POST "repos/$GH_REPO/statuses/$PR_HEAD" \
        -f state="$state" -f context="$context" -f description="$text" \
        -f target_url="$GITHUB_SERVER_URL/$GH_REPO/actions/runs/$GITHUB_RUN_ID/attempts/$GITHUB_RUN_ATTEMPT" > /dev/null; then
        printf 'Reported %s: %s\n' "$context" "$text"
        exit 0
    fi
    sleep "$pause"
done
# The checks themselves decide this job. Without a report the PR still gets
# its full checks once it reaches the front.
echo "::warning::Could not report the $context status on the PR head."
