# GitHub review merge gate

This checkout does not publish the GitHub commit status **FireController
review gate**. The daemon has no `--merge-gate-config` option and the deploy
helper is not part of this slice.

The [historical donor merge-gate contract](https://github.com/FireController-FireDevOps/FireController/blob/61b501b1c5a3d5cffe3a6996a0588eca085c2782/docs/github-merge-gate.md)
retains the complete signal, configuration and qualification details. Those
instructions apply to the matching donor runtime, not this checkout.

## What the signal proves

Use the current [observed readiness](review-readiness.md#composition-boundary)
and [review orchestration](reviews.md#implementation-status) contracts for
local review, source and CI facts. An as-of readiness result is not a
published GitHub status, a merge action or permission to merge. A status
retained from another runtime does not prove this checkout can publish,
reconcile or revoke it.

## Configuration

No merge-gate setup or enablement command is available in this checkout.
Do not change GitHub branch protection, required checks or credentials based
on the historical donor configuration.

## Rollout and rollback

When a deployment relies on the donor's status, preserve the existing
protections. A matching qualified runtime and an authorized operator must
verify its published approvals and recovery before changing that setup.
Native readiness remains separate from GitHub merge enforcement.
