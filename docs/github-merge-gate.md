# Review readiness and merge authority

## What the signal proves

Use the current [observed readiness](review-readiness.md#composition-boundary)
and [review orchestration](reviews.md#implementation-status) contracts for
local review, source and CI facts. An as-of readiness result is not a merge action
or permission to merge. Preserve existing GitHub branch protections.

## Checking the merge target

Immediately before sending a merge or auto-merge change, the provider reads
the PR again and stops if its identity, head commit or target branch changed.
[GitHub’s merge request](https://docs.github.com/en/graphql/reference/pulls#mergepullrequestinput)
can require the expected head commit. It cannot lock the target branch.
A retarget between that final read and the write can still take effect.
The response check detects a mismatch but cannot undo a completed action.
