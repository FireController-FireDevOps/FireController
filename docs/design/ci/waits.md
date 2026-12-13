# What does a CI result prove?

## Invariants

- **TESTED** A fresh head or base mismatch supersedes the wait even if the old comparison comes back. [TestCIWatchUnreadSupersessionSurvivesLaterSourceRefresh](../../../internal/reviewexec/ci_watch_unread_source_test.go)
- **TESTED** A proven required failure can wake the caller while another required check is missing. [TestCIWatchProvenFailureWakesWithMissingRequiredCheck](../../../internal/reviewexec/ci_watch_failure_test.go)
- **TESTED** Waiting for changed proof requires both commits. [TestCIWatchRearmRequiresExplicitBaseBeforeAdmission](../../../internal/reviewexec/ci_watch_change_test.go)
- **TESTED** The Merge field reports GitHub's observed state independently of required CI. [TestMergeStatusReflectsGitHubIndependentlyOfRequiredCI](../../../internal/reviews/merge_status_test.go)

## Follow a comparison

A [CI wait](../../ci-wait.md) watches one to twenty distinct PRs without enrolling them, requesting reviews or rerunning jobs. Supply the head and base commits to wait for a particular comparison. Otherwise the first fresh matching observation supplies missing pins.

For a child targeting a feature branch, the wait takes required checks from the repository's default branch but evaluates the child's actual comparison. Passing says nothing about an untested future retarget. [TestObserveCIGateSelectsOnlyFinalBranchRequirementsForActualStackComparison](../../../internal/reviewprovider/ci_gate_observation_test.go)

| Result | How to read it |
| --- | --- |
| Passed or failed | Inspect each target. The first qualifying target in request order determines the outer result. Only `all_targets_passed` covers the batch. |
| Pending | Requirements, comparison or results still need proof. A timeout can return this state. |
| Attention | A selected workflow needs investigation. A failed job can wake the caller while the required gate stays pending. |
| Unconfigured | A verified empty gate supplies no passing result. |
| Superseded or closed | The comparison moved or the PR ended. Select the next comparison deliberately. |

To wait for changes after pass or failure, send the same head, the observed base and the returned observation key. Unchanged proof stays quiet. CLI waits default to 300 seconds and allow up to 900. MCP waits cap at 180 and flag a shortened request with `wait_capped`.

## Read the row alongside CI

**Merge** shows GitHub's view of this comparison. A clean PR can show **Ready**. GitHub can also report a rule block, conflicts, a draft, a branch behind its base, optional checks or hooks. Missing state stays unknown. After a parent move, the row can label CI **previous base** and replace Ready with **Waiting**. Merged and closed PRs drop these current indicators.

Check the separate [FireController gate](../reviews/merge-gate.md) for retained review requirements, [watched branches](watched-branches.md) for shared failures and [decision D18](../../decisions.md) for the distinction between review credit and current proof.
