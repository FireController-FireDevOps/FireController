# When does a branch failure alert?

## Invariants

- **TESTED** Each project selects its watched branches explicitly. Queue membership never adds one. [TestWatchedBranchCIAlertsOperators](../../../internal/instancehealth/branch_ci_test.go)
- **UNTESTED** Only the watched branch's own push checks and the head's commit statuses determine its health, even when branches share a commit.
- **UNTESTED** A head with no applicable results cannot clear an existing alert.

## Follow one branch

The project can select up to ten names at setup and replace the list later. An empty list watches nothing. Monitoring needs a configured GitHub reader. It checks the current branch head independently of [PR waits](waits.md).

1. Use the newest result per check name and per status context. Failed, timed-out and startup-failed checks count, as do failure and error statuses. Cancelled, skipped and neutral runs alone never raise an alert.
2. Open one issue per project and branch. A changed set of failures notifies operators again. After an hour open, the issue becomes critical. The last known green head gives a comparison point. The [contact feed](../../project-roles.md#contact-feed) can also inform the project.
3. While the base is red, suppress the PR owner's idle reminder for failing required CI on that base. Other review work still needs attention.
4. A clean rerun or removing the branch clears the issue. A running head with no proven failure, a failed read or a head with no applicable results should preserve the prior state.

## Two ways to misread a head

**VIOLATION**. Two branches can point to the same SHA. FireController filters by push event and check suite but lacks the pushed branch name. A push to the other branch can turn this one red. See `internal/reviewprovider/actions_head.go:12–16` and `internal/instancehealth/branch_ci.go:43–57`.

**VIOLATION**. FireController checks event type only when the initial results are red or running. A green result from an unrelated workflow can clear an alert even if the branch has no applicable checks. See `internal/instancehealth/branch_ci.go:183–205`.

See [watched branch CI](../../instance-health.md#watched-branch-ci) and [B13](../../behaviour-register.md#b13-watched-branches-are-picked-at-project-setup-never-derived).
