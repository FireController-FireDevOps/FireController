# Which PR gets the next review?

## Invariants

- **TESTED** The queue and the review selectors use the same priority order. [TestQueuePriorityHTTPAndFrontUseSameTopology](../../../internal/reviewexec/queue_priority_test.go)
- **TESTED** Hosted and CLI choose their next PR independently. [TestFrontsSelectionPrefixCurrentPolicyAndIndependentChannels](../../../internal/reviewexec/front_test.go)
- **TESTED** A blocked PR can keep its place while a later eligible PR starts. [TestEarlierBlockedPRDoesNotHoldLaterPR](../../../internal/reviewexec/priority_independence_test.go)
- **TESTED** Automatic selection holds an oversized PR before spending an attempt. [TestAutomaticReviewFileLimitHoldsBeforeAttempt](../../../internal/reviewexec/file_limit_override_test.go)

## Read the queue

Enrolling a PR gives it a place and initializes missing [round controls](rounds.md). Delivery can show a placeholder while GitHub details arrive. Moving the PR changes its saved position. Merged PRs stay in history and drop out of selection.

**Auto** is the default. A priority mark lifts the whole known stack, even when only the child carries the mark. Within each priority group, standalone PRs precede stacks. A parent precedes its children. Ready peers precede drafts, with saved order breaking ties. A known merged parent can keep its remaining child in the stack group. If the relationships are ambiguous or cyclic, the affected rows keep their saved slots.

**Manual** uses saved order exactly. For example, given saved order C, B, A where C depends on A and B stands alone, Auto shows B, A, C. Marking C as priority gives A, C, B. Manual still shows C, B, A. None of these moves changes C's [comparison with A](stack.md).

## Follow a lane

1. A manual start or enabled automatic scheduler looks for the first eligible PR in that channel. An explicit request can ask to skip queue order. The target still needs valid source, permission and capacity. Only a separate explicit override can bypass the project file ceiling.
2. Skip finished lanes and paused targets. A parent busy fixing findings can still supply the correct base for its child. A missing or moved base can block the child too. An account hold can affect many PRs at once.
3. Check the chosen comparison again before spending provider capacity. If Hosted is cooling down on A, CLI can start on A or proceed to B. The [CodeRabbit rules](coderabbit.md) determine when another request can start.
4. Follow the [row pills](pills.md) through execution and decisions. A lane can move on while the original PR still owes fixes. Use the [merge gate](merge-gate.md) to judge the front PR.

The displayed front describes the last verified part of the queue plus current local facts. If that part runs out or the comparison changes, the next front may be unknown until selection runs again. Reading the queue never books a review.

See [queue sorting](../../reviews.md#project-queue-sorting), [fronts](../../review-fronts.md), [scheduling](../../review-scheduling.md), [settings](../../settings.md), [decisions D07, D14 and D18](../../decisions.md) and the [behaviour register](../../behaviour-register.md).

## How far does a hold reach?

| Hold | Effect |
| --- | --- |
| PR pause | Skip new reviews for this PR in both lanes. Already issued work can finish. |
| Channel closed or tapered | Skip that PR in this lane. Its outstanding decisions and fixes remain visible. |
| Hosted waiting for a start or review allowance | Other PRs in the Hosted lane wait. An account chat cooldown reaches other projects sharing the account too. |
| CLI login busy or out of quota | Try another eligible login. When none is available the request waits. |
| Operator dispatch hold | Stop new provider calls for the affected channel, including work in preparation. An instance hold wins over a project override. Existing work can settle. |

[TestDispatchHoldBlocksSelectionReservationAndAdmission](../../../internal/reviewexec/attempts_test.go) covers the operator control. [B02](../../behaviour-register.md#b02-blocked-work-reminds-its-owner-at-once-1-hour-then-every-4-hours) describes owner reminders for blocked work.
