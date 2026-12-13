# What survives a stack change?

## Invariants

- **UNTESTED** A push, parent move or retarget never discards a running review or costs a finished review its taper credit.
- **TESTED** Both channels keep finalized progress and the original comparison through rewrites and retargets. [TestCommitDecoupledProgressKeepsCompletedNativeChannel](../../../internal/reviewexec/commit_decoupled_progress_test.go)
- **TESTED** Pending findings and fixes follow the PR across comparisons. [TestPRActionableDebtKeepsFindingsAndRoutesAcrossComparisonChanges](../../../internal/reviewexec/pr_actionable_debt_test.go)
- **UNTESTED** An explicit request for one head must stop if that head changes. [B11](../../behaviour-register.md#b11-a-stale-review-request-is-replaced-or-reported-never-silently-rebound)
- **UNTESTED** Auto-restack skips a PR under review or awaiting fixes, including when work starts during preparation.

## Parent, child and replacement

Consider A targeting the default branch and B targeting A. The base branch identifies B's parent. In stacked mode FireController needs a unique open parent in the same repository and checks the chain back to the delivery branch. The actual parent must be enrolled for dispatch. A can be busy reviewing or fixing while B starts against a verified A.

| Event | What changes |
| --- | --- |
| A advances | New B requests need a fresh parent comparison. A stale direct base can show **Parent changed**. A stale ancestor can hold several descendants. A parent change alone does not activate the Hosted cutoff below. |
| B gets a commit or rebase | Earlier results still describe the old code. The next review must use the new head. Refresh CI and merge facts. Ask explicitly for extra rounds if needed. |
| A merges and B retargets | B keeps its own progress. Verify the new base before treating B as a front PR for the [gate](merge-gate.md). |
| B folds into C | C keeps C's history. B's rounds never transfer to C. Account for B's fixes and routes before retiring a superseded entry. A normal merged entry stays visible. |

[Comparison identity](../../reviews.md), [TestHostedProgressSurvivesGitChangesWithinRepositoryAndPR](../../../internal/reviewexec/hosted_comparison_test.go) and [TestQueueRemovalExplicitSupersededMergedPreservesEvidence](../../../internal/reviewexec/queue_remove_merged_test.go) cover the history boundary.

## Before a review starts

A fresh PR observation can retire an older queued automatic request for the previous head. The scheduler can then select the new one. Preparation can also replace a proven unused request with a linked successor. The old request shows `source_superseded`. The successor preserves the retry limits. Possible external work prevents replacement. [TestQueuedIntentRebindRefusesStartedOrUnknownHistory](../../../internal/reviewexec/intent_rebinding_test.go)

**VIOLATION** of B11. The metadata sweep spares explicit requests, but preparation can replace one too, carrying order and file overrides to the new head. See `internal/reviewruntime/source.go:167–199` and `internal/reviewexec/intent_rebinding.go:192–215,287–299`. [TestSupervisorRebindsThenDispatchesCurrentComparisonExactlyOnce](../../../internal/reviewexec/intent_rebinding_test.go) exercises dispatch of a successor.

## Where recovery breaks

**VIOLATION** (fix in progress). Commit `f41b2df02` introduced a cutoff measured from the Hosted trigger. At least 40 minutes later, if publication is still unproven and the head changed or PR stopped being open, recovery can fail the attempt as `target_superseded` before reading the check. Even a previously confirmed start cannot veto that decision. See `internal/reviewruntime/hosted_recovery.go:70–79,274–279`. [TestRecoverHostedUnpublishedTriggerSupersededByNewHead](../../../internal/reviewruntime/hosted_recovery_test.go) covers the cutoff without a running check.

**VIOLATION** (fix in progress). A late result for that trigger can miss [round credit](rounds.md) altogether. Native recovery stops at the failed attempt. The external importer can match the trigger but hold the result because the original attempt has no final evidence. See `internal/reviewruntime/hosted_recovery.go:118–120` and `internal/reviewexec/external_hosted_sync.go:152–161,215–230`. Explicit abandonment has a separate [import path](coderabbit.md#when-results-arrive).

## Auto-restack

[Auto-restack](../../review-source.md#auto-restack) defaults off. Instance off wins. When enabled, it works parents first on stale PRs that owe reviews or block descendants that do. It skips recent commits for 15 minutes. It merges the parent tip into the child and pushes with a lease. For a merged parent it uses the parent's base tip and retargets after success. A conflict pushes nothing. Success is silent. A conflict or persistent failure blocking review goes to the owner. [TestRestackMergesTheMovedParentWithALease](../../../internal/reviewworkspace/restack_test.go)

**VIOLATION** of B10 in a race. FireController checks for reviews and outstanding fixes when listing candidates. The final callback checks only the live setting. A review starting in between need not change the head, so the lease can still permit the push. See `internal/reviewexec/restack.go:293–300,327–330`.
