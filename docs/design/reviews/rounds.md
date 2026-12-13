# When does a lane finish?

## Invariants

- **TESTED** Earned rounds and taper stay with the PR and channel through Git changes. [TestCommitDecoupledProgressPreservesExhaustionAndCleanTaper](../../../internal/reviewexec/commit_decoupled_progress_test.go)
- **TESTED** A verified usable partial CLI result counts once its findings are settled. An unqualified partial capture earns nothing. [TestUsablePartialRoundAdjudicationAndTaper](../../../internal/reviewexec/partial_round_test.go)
- **TESTED** “One more” buys a round beyond work already taken, including unfinalized results. [TestRoundCumulativeOneMoreIsBeyondUnfinalizedWork](../../../internal/reviewexec/round_cumulative_test.go)
- **TESTED** Reopening preserves the clean streak. A new minimum still applies. [TestRoundCumulativePreservesStreakMinimumAndMaxOnlyReopening](../../../internal/reviewexec/round_cumulative_test.go)

## What counts

A request occupies a slot while queued, preparing, posting, running, uncertain or awaiting decisions. A provider finish alone leaves the count unchanged. Once FireController has a qualifying capture and finalizes the source decisions, the operation earns one round. Fixes can still be due. A failed start, a limit reply or an ambiguous result earns none.

A **clean round** has zero accepted findings at finalization. Rejected, deferred and routed findings can all appear in a clean round. An acceptance breaks the streak, even if fixed immediately. Later corrections and receiving-PR decisions leave that historical count intact. A [routed finding](../../review-routes.md) follows its recipient until settled.

Manual Hosted imports require [explicit settlement](coderabbit.md). Three results on the same head can earn one round together. Recovery of an already released Hosted result can preserve findings without credit if the original grant is closed, full or replaced. [TestExternalHostedSettlementCountsThreeSameHeadResultsOnce](../../../internal/reviewexec/external_hosted_settlement_test.go) and [TestRoundCreditableMirrorsCompletionChecks](../../../internal/reviewexec/round_creditable_test.go) cover those boundaries.

## Work out the stopping point

| New lane | Minimum | Maximum | Consecutive clean rounds to taper |
| --- | ---: | ---: | ---: |
| Hosted | 2 | 3 | 2 |
| CLI | 2 | 6 | 2 |

Project defaults or an explicit enrollment choice can change these bounds. Later default changes leave existing controls alone. Stop at the cap, on explicit closure, or when both the minimum and clean streak are satisfied. Two clean rounds finish either default lane. With one accepted finding in round two, Hosted stops at three by its cap. CLI can taper at four if rounds three and four are clean.

Closing one lane withdraws undispatched requests and waives its outstanding minimum. An already posted review still needs settlement. Closure supplies no missing evidence and clears no fixes. Changing taper alone grants no rounds.

A grant replaces the limits and reopens the lane. With four completed and one pending, one more exact round sets both totals to six. A zero minimum and one more maximum sets the floor to four and cap to six. If the pending attempt fails, that zero minimum requires no replacement. Even with an earned streak, taper after a new grant waits for another eligible completion.

See [round controls](../../review-round-controls.md), [PR and channel completion](../../reviews.md#pr-and-channel-completion) and [B06](../../behaviour-register.md#b06-more-review-rounds-count-beyond-pending-work).
