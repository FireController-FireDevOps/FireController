# Why is GitHub holding the merge?

## Invariants

- **UNTESTED** The merge gate equals the queue view for the same PR and comparison.
- **TESTED** The gate judges the front PR on its own. A child still owing rounds cannot block it just by being in the stack. [TestMergeGateJudgesOnlyTheFrontPROnItsOwn](../../../internal/mergegate/gate_test.go)
- **TESTED** The gate carries lane completion across head and base changes. [TestMergeGateUsesLaneCompletionAcrossComparisonChanges](../../../internal/reviewexec/merge_gate_test.go)
- **TESTED** Front PRs sharing a test-merge commit share one GitHub status. [TestMergeGatePublishesOneStatusForSharedTestMerge](../../../internal/mergegate/gate_test.go)

## Read the front PR

Start with an open, queued PR targeting the configured default branch. Several independent PRs can qualify. A stacked child takes its turn after retargeting. The next PR selected for review can be different.

1. Check the PR's required lanes. They must be finished or explicitly closed. Without configured rounds the gate looks for retained coverage. Running or queued work and pending results in either lane still hold. Check fixes, incoming and unassigned routes, and obligations brought over from earlier systems.
2. Verify GitHub's test merge for the current head and base. The gate checks configured native CI there. It can use exact head results when the merge has no other results, but success still requires a verified test merge.
3. Combine all front PRs sharing that test-merge SHA. Each must pass because GitHub stores one status per commit and context. Recheck before publishing.

**Pending** covers waits such as CI, outstanding rounds and results. **Failure** includes a failed required check, open routed work or invalid policy. Both block when GitHub requires the status. **Success** leaves GitHub's own approvals, branch rules and conflict checks in force. FireController never merges the PR.

## Where the two disagree

**VIOLATION**. With all lanes closed and an unread Hosted import as the only outstanding work, the row can say **Review closed** while the gate waits for evidence. The Hosted lane can show the hold, but the PR badge omits the unread flag supplied to that lane. See `webapp/src/review-fronts.ts:364–403`, `internal/reviewexec/round_progress.go:213–218`, `internal/reviewexec/cli_coverage.go:137–146` and `internal/reviewexec/merge_gate.go:136–149`.

The badge also considers the selected lanes, while only required lanes must finish for the gate. Optional work already underway still matters. Read the individual lanes and the GitHub status reason alongside the badge.

Publication is asynchronous. A prior green can persist until a successful recheck or revocation. The [GitHub merge gate](../../github-merge-gate.md) covers timing, restart and publication. See [B04](../../behaviour-register.md#b04-a-stack-is-a-queue-the-merge-gate-judges-only-its-front-pr) and [B29–B31](../../behaviour-register.md#b29-the-merge-gate-explains-review-holds).
