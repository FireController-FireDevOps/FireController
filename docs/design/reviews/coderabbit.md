# How FireController uses CodeRabbit

## Invariants

- **TESTED** Automatic Hosted dispatch waits for a confirmed start before moving on. [TestHostedLaneStaysSerialUntilFrontRunIsConfirmed](../../../internal/reviewexec/hosted_confirmed_running_test.go)
- **TESTED** A check can prove activity without proving completion. [TestHostedCheckRunShowsActiveReviewAndYieldsToProcessingComment](../../../internal/reviewruntime/hosted_processing_observation_test.go)
- **UNTESTED** A running CodeRabbit check rules out a stuck-review alert.
- **UNTESTED** A chat cooldown stops every Hosted lane on the account, whichever command received the refusal.
- **TESTED** A CLI request can try another eligible login without creating a second request. [TestCLIAccountPoolUsesIndependentAllowanceAndKeepsOneOperation](../../../internal/reviewexec/cli_accounts_test.go)

## Hosted timeline

1. Verify the source and check for existing activity. Ask for allowance with `@coderabbitai rate limit`. A reply must belong to that query. Silence earns no permission.
2. On a positive answer, record the existing GitHub comments and reviews. Recheck admission and post `@coderabbitai full review` with an identifier tied to the attempt and head. After an uncertain post, look for that identifier before doing anything else. [TestHostedDriverLostPostRecoveryDoesNotRepost](../../../internal/reviewruntime/hosted_driver_test.go)
3. The posted trigger means **Requested**. On an active observation still awaiting publication, FireController can read GitHub's configured CodeRabbit check run or commit status on the original head. It reads the selected source only. Activity must start at or after the trigger. A matching progress comment can supply richer evidence.
4. Once the start is confirmed, another eligible PR can ask for allowance while this one runs. FireController keeps observing the original. The result needs attributable publication and a verified inventory, including supported findings outside the diff. A green check alone supplies neither.

**VIOLATION** (fix in progress). After an hour without a qualifying transition, health can warn on an active or uncertain Hosted operation even while its check is running. The scan ignores check activity. See `internal/instancehealth/monitor.go:439–459`. [TestStuckHostedActiveAlertsAfterAnHour](../../../internal/instancehealth/instancehealth_test.go) covers the timer. [Moved-head recovery](stack.md#where-recovery-breaks) can skip the check read altogether.

## Which clock is holding the lane?

- **Review allowance** controls the project's Hosted lane. A stated cooldown holds other PRs too. A silent query gets spaced reads, one re-ask after ten minutes and a further thirty-minute wait. See [B01](../../behaviour-register.md#b01-hosted-reply-wait-backs-off-then-re-asks-once) for backoff and limits.
- **Chat allowance** spans repositories on the account. The observed budget of 25 messages per hour in [TestHostedChatCooldownExactAttributedNegative](../../../internal/reviewprovider/hosted_chat_cooldown_test.go) includes queries, review commands and replies in CodeRabbit threads. FireController reacts to the provider's refusal. It has no local counter guaranteeing a free message. For a query refusal it retains the deadline, falling back to an hour when the wait is unreadable. Automatic work retries in queue order after the hold. [TestHostedChatCooldownHoldsTheLaneThenRetriesTheStoppedFront](../../../internal/reviewexec/hosted_confirmed_running_test.go)
- **GitHub read throttling** can postpone source verification even after CodeRabbit's timer expires. A countdown predicts another check, never a guaranteed start.

**VIOLATION** of [B14](../../behaviour-register.md#b14-hosted-dispatch-is-serial-until-coderabbit-confirms-the-run-then-moves-on). A chat refusal on the full-review command stops that attempt but loses the deadline. Other projects can ask too soon. The shared hold reads only allowance-query records. See `internal/reviewprovider/hosted_rejection.go:69`, `internal/reviewprovider/hosted_publication.go:402–404` and `internal/reviewexec/hosted_chat_cooldown.go:19,79`.

## When results arrive

FireController can pick up a review started directly on GitHub even while automatic dispatch is paused. It preserves the reviewed head and reconciles exact duplicates with native results. Pending external results hold new Hosted work on that PR through pushes. CLI and already posted reviews can continue. [Settle manual results](../../github-observation.md#settle-manual-hosted-results) with decisions and fix proof. One selected batch can earn one round or none.

If the parser cannot verify a finished review, the agent can read the retained raw comments and record findings by hand. [B08](../../behaviour-register.md#b08-an-unreadable-coderabbit-review-is-shown-raw-never-read-by-ai) keeps that decision outside the controller. [Local settlement](../../hosted-settlement.md) distinguishes a verified external stop from abandoning a confirmed request. Abandonment leaves CodeRabbit free to finish. A supported late publication can enter the external archive once, without automatic taper credit. [TestExternalHostedAbandonedLateOriginalHeadPreservedOnce](../../../internal/reviewexec/external_hosted_abandoned_test.go)

## CLI logins

The CLI reviews an isolated copy of the admitted comparison. At start FireController picks a free eligible login from the current list. Each login has its own quota and parallel capacity, normally two slots, subject to available allowance and a daemon ceiling of four concurrent CLI workers. If every eligible account is exhausted the request waits for the earliest recheck. An attempt that starts keeps its login through recovery. Keep that login available until settlement.

A verified partial result can count under the [round rules](rounds.md). Proven process exit plus definitively unreadable output can release the PR with the original capture retained and zero credit. A transient read error keeps the hold. [TestUnreadableCLISettlementRequiresExitAndPreservesCustody](../../../internal/reviewexec/cli_restart_settlement_test.go)

See [execution](../../review-execution.md), [scheduling](../../review-scheduling.md) and [provider observations](../../provider-observations.md).
