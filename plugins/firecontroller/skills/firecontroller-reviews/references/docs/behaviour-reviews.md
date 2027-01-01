# Reviews and queue decisions

[Behaviour register](behaviour-register.md)

## B01 Hosted reply wait backs off, then re-asks once

- **Rule:** On a missing Hosted allowance reply, [check the same query with backoff](review-execution.md#waiting-for-an-allowance-reply). Ask again only once. An attributable reply can trigger one replacement subject to cooldown. Bound the chain and remind the PR owner if the retry goes unanswered (B02).
- **Why:** CodeRabbit answers late under load. Without the wait a lane stalls forever; without the backoff and cap it reposts queries in a loop.
- **Origin:** 11b39a9f (3 Dec 2026), wrongly removed in c291fe4c, restored in e97163c2 (11 Dec 2026).
- **Pinned by:** `internal/reviewexec/hosted_reply_wait_schedule_test.go`: `TestHostedReplyWaitScheduleIsBensDesign` (steps, 2 hour window, chain cap, 10 and 30 minute waits by value); `internal/reviewruntime/hosted_reply_wait_test.go`: `TestHostedReplyWaitRechecksWithoutRepostAndFilesOneReplacement`, `TestHostedReplyWaitEndsOnHeadChangeDeadlineAndAbandon`, `TestHostedReplyWaitHonoursStatedCooldown`, `TestHostedReplyWaitIgnoresReplyAfterNewerCommand`.

## B02 Blocked work reminds its owner: at once, 1 hour, then every 4 hours

- **Rule:** a review lane blocked on a PR (an owned condition) sends its owner a notice when it opens, a reminder an hour later, then one every four hours. It never escalates to the operator and never turns critical. It clears silently.
- **Why:** the owner is the one who can unblock it; operator escalation of agent work waits was noise.
- **Origin:** 9c903ab6 (9 Dec 2026); 24 hour escalation removed in a375cfd0 (11 Dec 2026).
- **Pinned by:** `internal/instancehealth/instancehealth_test.go`: `TestBlockedReviewRemindsOnlyTheOwner`.

## B04 A stack is a queue; the merge gate judges only its front PR

- **Rule:** stacked PRs merge one at a time from the front. The merge gate judges each queue's front PR on its own, not the stack as a whole.
- **Why:** the user merges slices one at a time; judging the whole stack blocked the front PR on work behind it.
- **Origin:** 2aff5903 (11 Dec 2026).
- **Pinned by:** `internal/mergegate/gate_test.go`: `TestMergeGateJudgesOnlyTheFrontPROnItsOwn`, `TestMergeGateHoldsIncompleteReviewAndUnqueued`.

## B06 "More" review rounds count beyond pending work

- **Rule:** granting N more Hosted or CLI rounds allows N reviews after every round already taken, including work still queued, running or awaiting adjudication. A minimum of 0 requires nothing more.
- **Why:** that is how people and agents read "more"; the old rule silently swallowed a round into pending work.
- **Origin:** 1e3dc90f (11 Dec 2026).
- **Pinned by:** `internal/reviewexec/round_cumulative_test.go`: `TestRoundCumulativeOneMoreIsBeyondUnfinalizedWork`, `TestRoundCumulativeGrantCountsBeyondPendingAndOriginalKeyReplay`.

## B07 Every unfinished review attempt keeps a pill

- **Rule:** a lane shows a pill for every unfinished attempt, even without a lane hold or with the round closed.
- **Why:** an attempt that vanished from the lane looked finished when it was not.
- **Origin:** 91732d28 (1 Dec 2026).
- **Pinned by:** `webapp/src/review-three-line-pill.test.tsx`: "keeps a pill for every unfinished attempt, even without a lane hold or with the round closed".

## B08 An unreadable CodeRabbit review is shown raw, never read by AI

- **Rule:** when the parser can't read a finished Hosted review, the controller keeps CodeRabbit's raw comments with PR, round, file and line and shows them as "couldn't read" in the tool (`review_hosted_unread_read`, `reviews hosted-unread`) and on the PR page, for the review agent to record by hand. A finding whose layout alone is unknown is imported as its raw text, marked "Layout not recognised", and decided like any other; an unreadable severity is said to be unknown, never guessed. The merge stays held until an agent has compared the review with the import, recorded by hand anything it lacks, and released it. No AI or API key runs in the controller. Each case also becomes a parser fix with a test.
- **Why:** an unread review used to hold its lane with nothing a person or agent could act on.
- **Origin:** b8f35df7 (11 Dec 2026); raw-text findings agreed by the user, 22 Dec 2026, if well checked; the hold kept by the coordinator, 23 Dec 2026.
- **Pinned by:** `internal/reviewexec/hosted_unread_comments_test.go`: `TestReadUnreadHostedShowsTheRawReview`; `internal/reviewruntime/hosted_unread_comments_test.go`; `internal/reviewprovider/hosted_unrecognised_test.go`; `internal/reviewexec/hosted_partly_read_test.go`.

## B10 Auto-restack is off by default and silent on success

- **Rule:** [Auto-restack](review-source.md#auto-restack) defaults to off, and instance off overrides a project opt-in. A pass already preparing checks the live switch before pushing. Off restores ordinary moved-parent notices and suppresses restack conflict wording. When enabled, every queued PR whose parent moved or merged is restacked, parents first, while it still owes a review or a PR owing a review waits behind it. Stacked PRs whose parent moved or merged get the parent merged into their branch (never rebased: a rebase dropped #163 commits on 12 Dec 2026) and are pushed with a lease (the PR is never merged, never over someone else's commits; PRs under review, with pending fixes or freshly pushed are skipped). A clean restack sends nothing. Only a conflict (or a restack failing for an hour) on a PR whose review is blocked reaches its owner, through that PR's one `review_blocked` notice worded as a conflict, on the B02 schedule. Never a health issue or banner entry.
- **Why:** it is a notice that review is blocked, not stack staleness; a PR that keeps changing must not spam its owner.
- **Origin:** auto-restack commit (12 Dec 2026). The next-in-line-only rule (to spare CI on the runners then shared with FireMUD) stranded #140, #163 and #143 three ways the same day; the user approved replacing it with restack-all on 12 Dec 2026 now that FC has its own runner pool (one CI run per stale slice).
- **Pinned by:** `internal/reviewexec/restack_test.go`: `TestRestackOnlyAConflictBlocksTheOwner`; `internal/reviewworkspace/restack_test.go`.

## B11 A stale review request is replaced or reported, never silently rebound

- **Rule:** a review request stays pinned to its exact head. A queued, undispatched automatic request whose PR head moved is cancelled as soon as the PR's metadata read shows it, and the scheduler asks for the current head. An explicit request is never moved or cancelled for a new head; it ends held `target_changed` at preparation and its requester is told once to ask again.
- **Why:** a request authorizes one comparison (overrides, quota baselines and markers are bound to it); waiting for its turn lost the lane's slot, and stale explicit requests went unnoticed.
- **Origin:** pinning 61e982b4 and e3e52656 (1-2 Nov 2026); retire and notice added 12 Dec 2026.
- **Pinned by:** `internal/reviewexec/moved_head_retire_test.go`: `TestMovedHeadRetiresOnlyQueuedAutomaticRequests`; `internal/instancehealth/instancehealth_test.go`: `TestStaleExplicitRequestTellsItsRequesterOnce`.

## B14 Hosted dispatch is serial until CodeRabbit confirms the run, then moves on

- **Rule:** automatic Hosted dispatch starts nothing else until CodeRabbit has visibly started the current review (its check run or progress comment for that review's trigger), so the front PR gets the slot on a one-per-hour plan. Once it is confirmed running, the next PR in queue order may ask whether another review can start. A stated CodeRabbit cooldown on any Hosted request of the project is the project's: it holds every Hosted request, automatic or asked for, until the stated time, even after the request that was told is cancelled or its PR gets a new commit. Meanwhile the first PR in queue order lines up without asking CodeRabbit, so queue order decides who goes first when it ends, and every waiting Hosted card shows the time left. Projects never share an allowance cooldown; a chat cooldown holds every lane on the account, and a request it stopped before the review was posted, automatic or asked for, goes back to its place in the queue and starts by itself afterwards, with no stopped notice. Each time an account meets its chat limit, one critical health alert reaches the operators and the phone and clears by itself when the limit ends, and waiting cards say "Chat limit", not "Rate limit".
- **Why:** paid and trial plans allow more than one review at a time; serial one-at-a-time reviews waste them, while a one-per-hour plan must not spam allowance queries. One PR's answer is valid for all of them.
- **Origin:** the user, 12 Dec 2026; the wait shared by every request and shown on every card, 22 Dec 2026; a review stopped by a chat cooldown goes back to its place in the queue and starts again by itself, asked-for ones included, 23 Dec 2026 ("Yes, it should retry after the chat limit, of course"); the chat limit named on the card and alerted each time, asked for the same day.
- **Pinned by:** `internal/reviewexec/hosted_confirmed_running_test.go`: `TestHostedLaneStaysSerialUntilFrontRunIsConfirmed`, `TestHostedCooldownHoldsTheWholeLane`, `TestHostedChatCooldownHoldsTheLaneThenRetriesTheStoppedFront`, `TestHostedChatCooldownNeverRequeuesAskedOrPostedWork`; `internal/reviewexec/stopped_notifications_test.go`: `TestStoppedNoticeSilentWhileChatCooldownWaits`; `internal/reviewexec/hosted_shared_cooldown_test.go`: `TestHostedCooldownIsSharedAfterItsRequestIsCancelled`, `TestHostedCooldownLinesUpTheNextPRPastAPausedOne`, `TestProgressNamesTheChatLimit`; `internal/instancehealth/chat_limit_test.go`: `TestChatLimitAlertsOncePerHitAndClears`; `internal/reviewexec/hosted_reopen_priority_regression_test.go`: `TestHostedAutomaticReopenedEarlierPRPrecedesRetainedLaterCooldown`; `internal/reviewexec/reservation_scope_test.go`: `TestReservationScopeHostedConfirmedRunReleasesAccount`.

## B16 Full race runs on the front of each stack, protected PRs and every push

- **Rule:** a same-repository PR whose base is another PR branch (a middle stack PR, ready or draft) runs the light checks (source/browser, packaged qualification, container, Windows smoke) with no race and no macOS, and reports `stack-validate`. Once its reviews close, one among the first PRs of its stack ([how many](settings.md)) also gets [the full run](https://github.com/FireController-FireDevOps/FireController/blob/9c0d7fc7ac9eeed3d11e746292b1ffbf22546d00/tools/ci/README.md#full-ci-for-the-first-prs-of-a-stack) there, still reported as `stack-validate`. Every PR into `main` or `develop`, every fork PR and every `develop` and `main` push require all twelve race shards. Only a `develop` push may count a [complete batch run](https://github.com/FireController-FireDevOps/FireController/blob/9c0d7fc7ac9eeed3d11e746292b1ffbf22546d00/tools/ci/README.md#batch-commits-on-develop) on the identical commit and workflow. Without that proof the push runs them itself. All of them run macOS too, except `develop` pushes (the user, 23 Dec 2026). A macOS smoke job GitHub never gave a runner does not fail `validate`; Windows and any Mac that ran must still pass (the user, 23 Dec 2026). The required `validate` check on a main-bound PR requires full race on its merge. A same-repository code PR into `main` races light, reporting `review-validate`, until the FireController review gate says all its reviews are closed; the gate then reruns its CI in full ([review-closed race](https://github.com/FireController-FireDevOps/FireController/blob/9c0d7fc7ac9eeed3d11e746292b1ffbf22546d00/tools/ci/README.md#review-closed-race)). [CI selection](https://github.com/FireController-FireDevOps/FireController/blob/9c0d7fc7ac9eeed3d11e746292b1ffbf22546d00/tools/ci/README.md#go-race-scope) defines eligibility.
- **Why:** each PR is raced in full once it reaches the front, before it can merge, so racing it earlier in the stack repeats the same work; `develop` and `main` pushes still catch anything a light run misses.
- **Origin:** On 28 Dec 2026 the user approved reuse on `develop` only for the identical commit with all checks proven. The user approved changed-package race on 12 Dec 2026 and replaced it with no race on middle PRs on 18 Dec 2026, because changed-package race still ran nearly the whole suite. On 19 Dec 2026 the user approved front-full, middle-light for the stack; the deepest-PR full run was dropped because it needed a write-token default-branch workflow that `main` keeps report-only. The user agreed the review-closed full race on 17 Dec 2026 and asked for it to be built on 23 Dec 2026, through the project coordinator: light checks on review-fix pushes, the full race once reviews close, and a PR never mergeable without it. On 1 Jan 2027 the user asked for full CI on the front three PRs of a stack.
- **Pinned by:** `tools/ci/test_exact_develop_push.py` `DevelopReuse`, `tools/ci/test_validate_ci.py` `test_batch_reuse_requires_develop_and_fresh_publication_inputs`, `test_light_mode_is_limited_to_verified_stack_pr_shape`, `test_develop_push_runs_windows_only_and_main_keeps_macos`; `test_macos_without_a_runner_holds_nothing_up`; `tools/ci/test_native_smoke_retry.py` `OnlyMacosLostTest`; `tools/ci/test_scheduling.py` `test_develop_pushes_skip_macos_and_other_full_runs_keep_it`; `tools/ci/test_development_checks.py` exercises the required validation gate.

## B17 A proven-ended CLI attempt releases its PR when its capture cannot be decoded

- **Rule.** FireController releases the PR reservation after durable process-exit proof and a definitive decoder refusal on the original retained bytes. It keeps the raw capture, original accounting and an audit of the settlement. A transient read refusal keeps the hold. The settlement grants zero review credit.
- **Origin.** The user, 12 Dec 2026.
- **Pinned by.** `TestUnreadableCLISettlementRequiresExitAndPreservesCustody` and `TestCLICaptureRecoveryDistinguishesDecoderAndReadRefusals`.

## B18 Oversized PRs hold before a review attempt

- **Rule:** automatic Hosted and CLI selection holds a PR above the project file ceiling as **Too many files** before creating a review attempt. A comparison at or below the ceiling is eligible again under the ordinary checks. The explicit per-request file-limit override is the only bypass. [Review execution](review-execution.md) owns the contract.
- **Why:** operators should see the size hold before automatic review work is spent.
- **Origin:** the user, 12 Dec 2026.
- **Pinned by:** `internal/reviewexec/file_limit_override_test.go` checks both lanes, zero attempts, selection at the cap, a smaller comparison after a push and the explicit override. `webapp/src/next-reviews.test.ts` checks the label while a later PR is up next.

## B24 Review dispatch holds stop new provider work

- **Rule.** The [dispatch settings](settings.md) gate new Hosted allowance queries and review posts and new CLI provider processes, including work already preparing. An instance hold vetoes a project override. Existing Hosted requests and running CLI attempts can settle.
- **Origin.** The user approved the live settings slice on 12 Dec 2026.
- **Pinned by.** `TestDispatchHoldBlocksSelectionReservationAndAdmission`, `TestObserveHostedAllowanceStopsPreparingBeforeNewQuery`, `TestObserveHostedAllowanceRecoversIssuedQueryAfterPreparationCancelled`, and the dispatch-hold cases in `TestHostedDriverFinalGuardsPreventReviewPOST` and `TestCLIDriverFinalGuardsPreventProcessStart`.

## B29 The merge gate explains review holds

- **Rule.** The [GitHub merge gate](github-merge-gate.md#what-the-signal-proves) names the front PR and its specific review hold in the published status, including when the final recheck finds the hold.
- **Why.** A generic failure gives the PR owner no way to tell whether the current comparison needs review or existing review work is still pending.
- **Pinned by.** `TestMergeGatePublishesSpecificReviewHold`.

## B30 The merge gate uses retained review lane completion

- **Rule.** A new head or base preserves the [merge gate's review lane completion](github-merge-gate.md#what-the-signal-proves). Required lanes must be finished or explicitly closed, and pending review work still holds the gate.
- **Why.** Updating the comparison does not reopen reviews that the queue already shows as done.
- **Origin.** The user, 13 Dec 2026.
- **Pinned by.** `TestMergeGateUsesLaneCompletionAcrossComparisonChanges`.

## B31 The merge gate checks review lanes and native CI

- **Rule.** The [merge gate](github-merge-gate.md#what-the-signal-proves) evaluates a front PR's review lanes by PR number and its native CI for the verified test merge. When front PRs share a test-merge SHA, a single GitHub status reports their combined result.
- **Why.** The gate follows review progress in the queue and the native CI result for the comparison GitHub may merge.
- **Origin.** The user, 13 Dec 2026.
- **Pinned by.** `TestMergeGatePublishesOneStatusForSharedTestMerge` and `TestMergeGateJudgesOnlyTheFrontPROnItsOwn`.

## B35 Routing a finding out of a PR releases that PR's merge gate

- **Rule:** the [merge gate](github-merge-gate.md#what-the-signal-proves) holds a PR on open work routed to it, not on work routed out of it. An unassigned route, the default when no fixing PR is obvious, stays visible as backlog and in readiness's `unassigned_routes_pending` warning but does not hold its source PR, the same as a route assigned to another PR.
- **Why:** routing exists so a finding can leave its source PR. On 19 Dec 2026 #203 was held by its own 90 unassigned routes while assigning them anywhere would have released it.
- **Origin:** the user, 19 Dec 2026 ("route if still needs fixing; unassigned is normal/default").
- **Pinned by:** `TestMergeGateUsesLaneCompletionAcrossComparisonChanges` (outbound unassigned and assigned routes pass; the receiving PR is held).

## B37 PRs queued by their author wait for nobody until reviews open

- **Rule:** a PR that [author-based queueing](review-execution.md#queueing-prs-by-author) added, while every lane its rule closed is still closed, is not next to review, not an owner work wait and not a stuck line. It counts as waiting work again once its lanes open.
- **Why:** dependency-bot PRs sit on the queue only for the merge gate; reporting them as waiting or stuck would bury real work.
- **Origin:** the user, 22 Dec 2026 (dependency-bot PRs on the queue).
- **Pinned by:** `internal/reviewexec/auto_enroll_test.go`: `TestAutoEnrollAddsChecksAndReviewsForeignCommits` (`AutoEnrolledUnreviewed` before and after reviews open).

## B41 Queue order decides the next review slot

- **Rule:** the queue works out one order, Priority included, and the scheduler takes the first ready PR from it, rechecked until the review starts. A PR ahead that has not filed a request yet is checked first and does not lose its turn; requests someone asked for follow the same order. A review that has started is never stopped or repeated; it has started once its request may have been sent to CodeRabbit. One that a restart stopped before that goes back to its place and is sent afterwards. A Hosted request whose comment is still missing from the PR more than ten minutes later counts as never sent, so the same PR asks again. A free slot [waits briefly for unchecked PRs](review-scheduling.md#queue-order-decides-the-next-slot), then the first ready request goes ahead. The selection decision history then names the PRs it started before.
- **Why:** a PR moved to the front was overtaken because a later PR had asked earlier.
- **Origin:** the user, 22 Dec 2026, who also accepted the two-minute exception, and on 24 Dec 2026 that a review stopped before it was sent is sent afterwards, and that a lost request is retried for the same PR.
- **Pinned by:** `internal/reviewexec/review_turn_test.go`: `TestReviewTurnChecksUnrequestedPRAheadFirst`, `TestReviewTurnOrderChangeDuringPreparation`, `TestReviewTurnLeavesStartedReviewAlone`, `TestReviewTurnStuckCheckGivesUpVisibly`, `TestReviewTurnLimitKeepsReadyRequestsInOrder`, `TestReviewTurnLimitKeptWhenCandidateChanges`, `TestReviewTurnRepeatedMovesBackOff`, `TestReviewTurnRejectsStaleDraftVerdict`, `TestReviewTurnRechecksLocalState`, `TestReviewTurnOvertakenWalkIsRetriedWithoutRequest`, `TestReviewTurnOldCachedReadDoesNotDecide`, `TestReviewTurnOvertakenRetryIsWalkedAgain`, `TestReviewTurnLiftedLocalHoldIsWalkedWithoutRequest`; `internal/reviewexec/launch_marker_test.go`: `TestStopAroundLaunchSendsAtMostOnce`, `TestPossiblySentReviewIsNeverQueuedAgain`; `internal/reviewruntime/hosted_lost_request_test.go`: `TestLostHostedRequestIsReleasedAfterTwoReadings`; `internal/reviewexec/walk_ending_test.go`: `TestEveryWalkEndingAfterRestartLeadsToAnotherWalk`, `TestEveryWalkEndingAfterSourceFetchTimeoutLeadsToAnotherWalk`, `TestEveryOtherWalkEndingLeadsToAnotherWalk`.

## B51 Pending review results lead the lane status box

- **Rule.** When a [review lane](browser-experience.md) has a pending execution count and no current status, adjudication or fixes label, the first line shows the awaiting-result count and the second line shows the round allowance and its details. A review that has not started yet reads "1 queued" instead of "1 awaiting review result".
- **Origin.** The user, 13 Dec 2026; "queued" until it starts, the user, 24 Dec 2026.
- **Pinned by.** `webapp/src/review-progress.test.tsx` checks the queued wording. `webapp/src/review-three-line-pill.test.tsx` checks a verified Hosted request after it starts running.

## B53 The queue merge control follows GitHub state, and auto-merge can be set early

- **Rule.** A project writer can merge a clean queued PR after its [review closes](review-workspace.md), and can turn GitHub auto-merge on or off at any time. Turning it on while reviews are open never merges the PR, and works only where GitHub requires the merge gate on its base branch; elsewhere the button stays off and says why on hover. When only the review check holds the PR, the merge label says "After reviews" instead of "Blocked". Buttons in the queue's Scheduling block, menu and popups capitalise each word ("Pause Reviews", "Auto-Merge On"), and "Auto-Merge" is written that way in the merge label too. While the count of incoming findings can't be read, FireController won't merge or turn auto-merge on. The control applies to every base branch. A merged row retains its merged badge and timestamp, when known, without a redundant disabled merge control. A known GitHub refusal greys out the matching action and explains why on hover. Unknown credential access leaves the control available. A draft can't turn auto-merge on, in the browser or through the API. GitHub turns auto-merge off when a PR becomes a draft, and nothing turns it back on.
- **Origin.** The user, 13 Dec 2026; drafts 22 Dec 2026; turning off at any time and unreadable counts 23 Dec 2026; turning it on early and the "After reviews" label 24 Dec 2026; the capitals 24 Dec 2026 ("I prefer upcase such as Reviews and -Merge On").
- **Pinned by.** `TestPullMergeRouteRequiresWriteAndClosedReviews`, `TestPullMergeTurnsAutoMergeOffWhileReviewsAreOpen`, `TestPullMergeTurnsAutoMergeOnWhileReviewsAreOpen`, `TestCIReviewCheckHoldsOnlyWhenEveryOtherRequiredCheckPassed`, `TestPullMergeReviewClosedNeedsReadableIncomingCount`, `TestPullMergePersistsSourceAndFallsBackOnlyWhenClean`, `TestMetadataPairReportsOnlyKnownMergeActionRefusals` and `webapp/src/review-scheduling.test.tsx`.

## B54 A Merge press waits out the merge gate's recheck

- **Rule.** When Merge is pressed while the merge gate is being redone, such as just after another PR merged, FireController [waits and then merges by itself](review-workspace.md#a-merge-press-waits-out-a-recheck). It drops the merge and says why if the PR's head or target branch changes, a check fails, reviews reopen or the wait expires. Several presses in a row all go through, in order, and none merges on a check from before another FireController merge. The row says "Rechecking" instead of "Ready" meanwhile, shows that a merge is waiting, and lets anyone who can merge cancel it. A refused merge gives the real reason.
- **Why.** Pressing Merge on the next PR right after the first was refused with "The PR changed", although nothing in it had.
- **Origin.** The user, 26 Dec 2026, after FireMUD #3643. The user agreed that Merge waits out the recheck and then merges by itself, if the PR's own code hasn't changed and its checks still pass. The 30 minute limit was our choice.
- **Pinned by.** `internal/reviewexec/merge_wait_test.go`, `TestMergeGateReportsWhatEachPassDecidedAndWithdrew`, `webapp/src/review-scheduling.test.tsx` and `webapp/src/review-queue-presentation.test.tsx`.

## B55 A running Hosted review survives source movement

- **Rule.** A confirmed running review stays visible on its original head through parent movement, head movement and restart. After local abandonment it is shown as Abandoned, distinct from a pending review or a verified provider stop. A readable result or proven provider stop replaces its pill. If a later CodeRabbit check on the same PR succeeds and its review is imported, the still-running older check is shown as No result and releases its lane. A later result can still replace the ended pill and earn its original round. A running check with a late result keeps its lane. After an hour without a result it alerts operations and the project coordinator (27 Dec 2026, FireMUD #3652). A validated late result earns its granted round and contributes to taper even after restacking, with one credit for an original request and its replacement.
- **Origin.** The user, 13 Dec 2026. A check on an earlier commit stayed in progress after a newer one passed. A newer result did not prove the earlier check had stopped. An explicit cancellation did.
- **Pinned by.** `TestStuckHostedActiveAlertsAfterAnHour`, `TestRunningHostedCheckAlertsItsCoordinatorOnce`, `TestRecoverHostedUnpublishedTriggerSupersededByNewHead`, `TestExternalHostedAbandonedLateOriginalHeadPreservedOnce`, `TestHostedOldRunningCheckEndsAfterNewerImportedReview`, `TestHostedNewerExternalPublicationReleasesActiveReservationAndKeepsLateCredit` and the abandoned Hosted attempt case in `webapp/src/review-three-line-pill.test.tsx`.

## B58 Routed findings reach the receiving PR's worker

- **Rule.** A finding routed to a PR sends that PR's review worker an inbox message when it is routed and again when it is accepted without a fix, even when that PR's own review lanes are closed and even when the worker made the change itself. See [PR inbox notifications](review-notifications.md#following-and-delivery).
- **Origin.** The user, 18 Dec 2026 (PR #206 showed an incoming finding after its Hosted rounds were used up, and nothing told its fixer).
- **Pinned by.** `TestIncomingRouteNotifiesReceivingPRWorker`.

## B64 Single PRs sit above every stack without Priority

- **Rule.** In Auto, a proven single PR (based on the delivery branch, with no children) always sorts above every stack that has no Priority, including a stack that can't be placed (for example its parent was closed). A Priority flag still moves its stack above ordinary singles. Stacks that can't be placed keep their place relative to the other ordinary stacks.
- **Origin.** The user, 20 Dec 2026 (new single PRs #3586 and #3587 sat below a stack frozen by its closed parent).
- **Pinned by.** `internal/reviews/queue_topology_components_test.go`: `TestTopologySinglesLeadEveryStackWithoutPriority`.

## B67 Findings have three severities

- **Rule.** Major, Minor and Trivial are the only severities, the same everywhere: counts, lists, search, agent reads and scores. A finding CodeRabbit calls Critical is Major, including findings stored before this rule; their stored record is not rewritten. A finding whose severity can't be read is shown as unknown.
- **Origin.** The user, 23 Dec 2026 ("the apps, as far as I'm concerned, only supports 3 types").
- **Pinned by.** `internal/reviews/timeline_test.go`; `internal/reviewexec/adjudication_severity_test.go`; `internal/reviewprovider/hosted_findings_test.go`.

## B68 Review rounds are scored major 5, minor 2, trivial 1

- **Rule.** A round's score adds 5 points for each accepted major, 2 for each minor and 1 for each trivial. It is for reading trends only. [The review graphs](browser-experience.md) show each round as a bar split by severity. Hosted and CLI never share a graph or a scale.
- **Origin.** The user, 23 Dec 2026 (3/2/1 made nine minors outscore three majors). The bars and the separate graphs: the user, 24 Dec 2026 ("one can taper to 0 while the other one's still got heaps of findings, so they cannot be mixed").
- **Pinned by.** `webapp/src/review-score-graphs.test.tsx`: `weights accepted findings, numbers loaded rounds from the total and smooths over three rounds`, `stacks a bar by severity, keeps a scale for each channel and shows a zero and an unknown round`.

## B69 "Levelled off" is advice only

- **Rule.** A PR's page says "Levelled off", with the reason beside it, on the Hosted or CLI graph whose last 3 rounds found no major and averaged 5 points or less, with no change of 1,000 lines or more between them. Each channel is judged by itself, never together. Otherwise nothing shows. It never adds, skips or stops a round. [Browser experience](browser-experience.md) owns the details.
- **Origin.** The user, 23 Dec 2026. Each channel by itself: the user agreed on 24 Dec 2026.
- **Pinned by.** `internal/reviews/levelled_off_test.go`: `TestLevelledOffRule`.

## B70 Findings are listed by severity, then decision

- **Rule.** An expanded review on a PR's page, and the single review page, list findings Major, Minor, Trivial, then unknown severity. Within each severity, routed come first, then accepted, then rejected. See [PR history inspection](browser-experience.md#pr-history-inspection).
- **Origin.** The user, 22 Dec 2026; three severities, 23 Dec 2026. Undecided first and deferred before rejected were our additions, not the user's choice.
- **Pinned by.** `webapp/src/review-history.test.tsx`: `lists findings by severity, then decision, and keeps each link on its own finding`.

## B87 Rejected, deferred and routed each mean one thing

- **Rule.** For review findings and routed ones alike: rejected means we won't fix it, because it is wrong, already handled, far-fetched or not worth it, and the reason says which. Deferred means it is real, but for later; it waits on its own quiet list and never blocks a PR. Routed means it needs fixing and is on the open list; unassigned is normal. A major finding is never deferred, and never rejected as not worth it. Deferred findings do not wait on a named job. See [Deferred findings](review-controls.md#deferred-findings).
- **Origin.** The user, 23 Dec 2026 ("I think thats simpler and better, agree"); the user agreed to add "already handled" on 24 Dec 2026. It replaces the 19 Dec meaning of deferred, a real finding not worth fixing at all, which left finished findings on a list of work. Telling later CLI reviews about rejected findings, except major ones, was our addition.
- **Pinned by.** `internal/reviewexec/deferred_test.go`; `internal/reviewexec/route_entries_test.go`: `TestUnassignedRouteEntryStaysVisibleOnItsOrigin`. The meanings themselves are wording that no test can check.

## B91 New findings block a merge through the merge gate, not by turning auto-merge off

- **Rule.** When a finding is routed to a PR or settled, the [merge gate](github-merge-gate.md) rechecks it straight away instead of waiting for its next pass. Auto-merge stays on: the PR waits while findings are open and carries on once they're settled. This only blocks where GitHub requires the gate's status.
- **Origin.** The user, 23 Dec 2026, choosing the check over switching auto-merge off, and wanting no constant checking.
- **Pinned by.** `TestMergeGateReviewChangeRequestsPassOnlyForChangedHold`, `TestRoutedFindingWakesMergeGate`.

## B93 A PR out of line in its stack messages its owner once

- **Rule.** When an open PR isn't based on the PR just before it in its stack, its owner gets [one message](review-notifications.md#a-pr-out-of-line-in-its-stack), and no more while it stays out of line on the same base.
- **Origin.** The user, 23 Dec 2026 ("broken stack should be a notification too"). Waiting for two checks in a row, so an ordinary restack stays quiet, was our choice.
- **Pinned by.** `internal/reviews/stack_breaks_test.go`: `TestStackBreakMessagesOwnerOncePerBreak`, `TestFindStackBreaks`.

## B94 The merge gate can pass a PR on GitHub's test merge against an earlier base

- **Rule.** With `accept_previous_base` on a project, the [merge gate](github-merge-gate.md#what-the-signal-proves) judges an unchanged, conflict-free PR on the test merge GitHub still offers against an earlier base, instead of holding it until that merge is regenerated. Reviews and native CI must pass exactly as on the current base. It is off by default, and only for branches whose rule does not require PRs to be up to date.
- **Why.** On FireMUD every merge into develop left the other PRs held until someone updated them and reran about an hour of CI.
- **Origin.** The user, 23 Dec 2026 ("turn on in firemud now and fix any issues we find"); the switch and its conditions were our choices, through the coordinator.
- **Pinned by.** `internal/mergegate/gate_test.go`: `TestMergeGateAcceptsPreviousBaseOnlyWhenConfigured`; `internal/reviewprovider/merge_gate_test.go`: `TestObserveMergeGateCIAcceptsPreviousBaseOnlyWhenAsked`.

## B102 A stuck review reaches the coordinator once

- **Rule.** When a PR's review work has waited long enough for its owner's first reminder, the project's coordinator gets one copy of it, so an owner waiting on the coordinator isn't stuck unseen. Never the opening notice, never a later reminder, nothing if the wait cleared first, and nothing extra when the owner is the coordinator. See [alerts](alerts.md).
- **Origin.** The user, 23 Dec 2026 (#230's two notices reached only its review worker, who was waiting on the coordinator; "as long as it's not too spammy").
- **Pinned by.** `internal/instancehealth/review_idle_coordinator_test.go`: `TestStuckReviewReminderCopiesCoordinatorOnce`.

## B104 A review lost to a push or base change is asked for again

- **Rule.** When a push or a changed base branch makes CodeRabbit stop a running Hosted review, FireController frees the lane within minutes, uses no round, asks for the review again within the usual limits and tells the PR's agent once that a CodeRabbit review was wasted. It waits until pushes stop arriving before asking again, and CI and review waits tell agents to hold pushes while a Hosted review runs, unless one can't wait; nothing blocks it. That includes a review someone asked for; it is filed as a new request, so B11 still holds for the old one. A base change never leaves a review stuck. A review that still finishes on the old commit counts as before. Auto-restack never moves a PR with a running review in either lane, rechecks right before it moves one, and catches up once the review ends. See [review execution](review-execution.md#hosted-reviews-lost-to-a-pr-change).
- **Origin.** The user, 24 Dec 2026, reported by the FireMUD coordinator (protecting a running Hosted review can't live only in FireMUD). The 3-minute second read, the 5-minute wait after the last push, the wording and who is told were our choices. #142 stayed stuck after a base change on 12 Dec, and #203 kept its lane for hours after a push on 18 Dec.
- **Pinned by.** `TestRecoverHostedStoppedAfterMoveSettlesEarly`, `TestRecoverHostedResultForAnotherBaseSettles`, `TestLostHostedReviewAsksAgainWithinLimitsAndTellsTheAgentOnce`, `TestLostAutomaticHostedReviewLeavesTheNextRequestToScheduling`, `TestExternalHostedAbandonedLateOriginalHeadPreservedOnce`, `TestWaitsReportAHostedReviewRunningOnTheCurrentHead`, `TestRestackWaitsForAReviewInEitherLane` and `TestRestackOnlyAConflictBlocksTheOwner`.

## B108 Every PR waiting for a review shows its place, then what it waits for

- **Rule.** A waiting Hosted or CLI lane shows its place in that lane's queue first ("2nd in Hosted queue"), whether or not its review has been requested yet, then the one thing it waits for: the CodeRabbit limit with the time left, or else the PR before it ("after #N Hosted"). A running Hosted review is named as what a PR waits for only until CodeRabbit confirms its start (B14). PRs that are paused, held, owing work or finished have no place and keep their own label. See [review scheduling](review-scheduling.md).
- **Origin.** The user, 25 Dec 2026 ("1st in queue" and "Waiting for #N" read like two systems mixed together). Which PRs are skipped was our choice.
- **Pinned by.** `internal/reviewexec/round_progress_places_test.go`: `TestRoundProgressNumbersEveryWaitingPR`; `webapp/src/review-three-line-pill.test.tsx`: "every waiting lane shows its place, then what it waits for".

## B109 A place in the queue counts as the next review

- **Rule.** The lane and its rounds dialog count one review as queued as soon as the lane has a place. With two reviews left, both say “1 more after this” whether the request has been made or not. Lanes without a place keep their existing wording. Only the display changes. [B06](#b06-more-review-rounds-count-beyond-pending-work) still governs what a grant saves.
- **Origin.** The user, 27 Dec 2026, comparing FireMUD #3659 and #3681.
- **Pinned by.** `webapp/src/review-three-line-pill.test.tsx` and `webapp/src/review-scheduling.test.tsx` compare both stages on Hosted and CLI.

## B113 Open subagent findings hold the merge

- **Rule.** Open [subagent findings](subagent-reviews.md#review-authority) hold the PR across pushes and remind its owner like CodeRabbit findings. They leave provider scheduling and credit unchanged.
- **Origin.** Ben, 27 Dec 2026.
- **Pinned by.** `internal/reviewexec/subagent_hold_test.go` and `webapp/src/next-reviews.test.ts`.

## B114 Correct finding severity during adjudication

- **Rule.** A decision can [correct severity](review-controls.md) while preserving the reviewer's rating. Lowering a Major requires a separate reason. Current counts and restrictions use the correction. Finalized summaries remain frozen.
- **Origin.** Ben, 28 Dec 2026.
- **Pinned by.** `internal/reviewexec/severity_correction_test.go`, `internal/reviews/severity_correction_test.go` and `webapp/src/review-finding-display.test.tsx`.

## B120 Agents change everyday review settings themselves

- **Rule.** A project writer can change how deep in a stack full CI runs, how often PRs and CI are polled, and the time limits on review preparation, dispatch and Git fetches, for its own project. The [history](settings.md#access-and-tools) names the sign-in that made each change. Stop switches, automatic pushes, CI wiring and instance values still need a manager.
- **Origin.** The user, 1 Jan 2027. Which settings count as everyday was our choice.
- **Pinned by.** `internal/settingsmodel/model_test.go`: `TestEverydayReviewSettingsNeedOnlyProjectWrite`; `internal/opvars/settings_test.go`: `TestProjectWriterChangesEverydayReviewSettings`.
