# Behaviour Register

> Reference material from the donor branch. It is not an availability or qualification claim for this release. Use the connected instance's registered APIs and the current operator runbook for actionable commands.

**In short:** this donor register records behaviours Ben decided and their intended test coverage. Its separate approval convention is historical; [design changes go through pull-request review](decisions.md), and existing authorization requirements still apply. Unlinked test pins are historical references until verified, not evidence of tests in this checkout or of a current execution.

This is a lighter cousin of FireMUD's ADRs: one short entry per decided behaviour, no review metadata. [Design decisions](decisions.md) records architecture; this page records product behaviour that agents have broken or removed before. The owning design document still holds the full contract.

## How to add an entry

Record behaviour approved through the applicable pull-request review, including decisions Ben has made that the approved change records. Keep it to: what the rule is, why, the origin commit, and the test that pins it. If no test pins it, write `Gap` and say what is unpinned; do not write a large test just to fill the field. When retiring an entry through the applicable review process, say which commit replaced it.

## Entries

### B01 Hosted reply wait backs off, then re-asks once

- **Rule:** when a CodeRabbit allowance query gets no reply in time, the lane holds `hosted_allowance_reply_pending` and rechecks without reposting on a 2, 5, 10, 20, 30 minute backoff (the last step repeats, and no check passes the wait's end). The first wait lasts 10 minutes; a silent query is then re-asked once and the re-ask waits 30 minutes. Holds older than 2 hours are not picked up. A reply attributed to the waiting query files one replacement request; a stated cooldown defers it. The first unanswered deadline files the single re-ask replacement (`no_reply_reasked`); a second unanswered deadline records `no_reply` without another replacement. The chain is capped at 3. This checkout does not send a stopped-request notice; inspect the [retained operation](review-operations.md#discovery-and-compact-status) for the current outcome. Owner reminders were part of the historical donor design (B02).
- **Why:** CodeRabbit answers late under load. Without the wait a lane stalls forever; without the backoff and cap it reposts queries in a loop.
- **Origin:** 11b39a9f (3 Dec 2026), wrongly removed in c291fe4c, restored in e97163c2 (11 Dec 2026).
- **Pinned by:** `internal/reviewexec/hosted_reply_wait_schedule_test.go`: `TestHostedReplyWaitScheduleIsBensDesign` (steps, 2 hour window, chain cap, 10 and 30 minute waits by value); `internal/reviewruntime/hosted_reply_wait_test.go`: `TestHostedReplyWaitRechecksWithoutRepostAndFilesOneReplacement`, `TestHostedReplyWaitEndsOnHeadChangeDeadlineAndAbandon`, `TestHostedReplyWaitHonoursStatedCooldown`, `TestHostedReplyWaitIgnoresReplyAfterNewerCommand`.

### B02 Blocked work reminds its owner: at once, 1 hour, then every 4 hours

- **Historical donor rule:** a review lane blocked on a PR (an owned condition) sends its owner a notice when it opens, a reminder an hour later, then one every four hours. It never escalates to the operator and never turns critical. It clears silently.
- **Current checkout:** no `review_blocked` owner reminders or stopped-request notices are sent. Inspect [retained review operations](review-operations.md#discovery-and-compact-status) and notify the responsible person explicitly if action is needed.
- **Why:** the owner is the one who can unblock it; operator escalation of agent work waits was noise.
- **Origin:** 9c903ab6 (9 Dec 2026); 24 hour escalation removed in a375cfd0 (11 Dec 2026).
- **Pinned by:** `internal/instancehealth/instancehealth_test.go`: `TestBlockedReviewRemindsOnlyTheOwner`.

### B03 The health banner shows real faults only

- **Rule:** the health list, banner and phone pushes show real faults. Agent work waits (owned conditions) stay off them. The opt-in, non-critical "stuck work" line includes eligible front-of-queue PR waits and stalled reviews. Overdue job or launch conditions were historical donor behavior, not inputs to this checkout's `stuck_review_operation` projection. See [quiet-work status](job-state.md#quiet-work) and [instance health](instance-health.md). Platform faults show on every project page to those who may see them; stuck work shows only on its own project's pages, to its readers.
- **Why:** a banner full of normal waits hides the faults that need Ben.
- **Origin:** a375cfd0 (11 Dec 2026); project scoping, Ben 20 Dec 2026 ("same user" sees platform alerts everywhere; stuck jobs are not platform alerts).
- **Pinned by:** `internal/instancehealth/instancehealth_test.go`: `TestFaultStopAlertsOnlyForRealFaults`, `TestBlockedReviewRemindsOnlyTheOwner`; `webapp/src/health-banner.test.tsx`: "shows front-of-queue stuck work as its own non-critical line, without health issues".

### B04 A stack is a queue; the merge gate judges only its front PR

- **Rule:** stacked PRs merge one at a time from the front. The merge gate judges each queue's front PR on its own, not the stack as a whole.
- **Why:** Ben merges slices one at a time; judging the whole stack blocked the front PR on work behind it.
- **Origin:** 2aff5903 (11 Dec 2026).
- **Pinned by:** `internal/mergegate/gate_test.go`: `TestMergeGateJudgesOnlyTheFrontPROnItsOwn`, `TestMergeGateHoldsIncompleteReviewAndUnqueued`.

### B05 GUI times are relative

- **Rule:** ordinary timestamps in the website show relative ages ("5m ago", "Requested 3m"), never clock times; the precise time is on hover or in source details. Raw kinds, IDs and timestamps stay out of the banner.
- **Why:** a relative age answers "how long has this been waiting" at a glance, in any time zone.
- **Origin:** 70b0f57c (19 Oct 2026, shared `relativeAge`); banner and issue text b8bb19a6 (6 Dec 2026). Contract: [browser experience](browser-experience.md).
- **Pinned by:** `webapp/src/relative-time.test.tsx`: "distinguishes unknown, future, recent and older dates"; `webapp/src/health-banner.test.tsx`: "shows plain labels and relative times, never raw kinds, IDs or timestamps".
- **Gap:** no test checks that other pages (queue cards, lanes, jobs) use relative ages rather than clock times.

### B06 "More" review rounds count beyond pending work

- **Rule:** granting N more Hosted or CLI rounds allows N reviews after every round already taken, including work still queued, running or awaiting adjudication. A minimum of 0 requires nothing more.
- **Why:** that is how people and agents read "more"; the old rule silently swallowed a round into pending work.
- **Origin:** 1e3dc90f (11 Dec 2026).
- **Pinned by:** `internal/reviewexec/round_cumulative_test.go`: `TestRoundCumulativeOneMoreIsBeyondUnfinalizedWork`, `TestRoundCumulativeGrantCountsBeyondPendingAndOriginalKeyReplay`.

### B07 Every unfinished review attempt keeps a pill

- **Rule:** a lane shows a pill for every unfinished attempt, even without a lane hold or with the round closed.
- **Why:** an attempt that vanished from the lane looked finished when it was not.
- **Origin:** 91732d28 (1 Dec 2026).
- **Pinned by:** `webapp/src/review-three-line-pill.test.tsx`: "keeps a pill for every unfinished attempt, even without a lane hold or with the round closed".

### B08 An unreadable CodeRabbit review is shown raw, never read by AI

- **Rule:** when the parser can't read a finished Hosted review, the controller keeps CodeRabbit's raw comments with PR, round, file and line and shows them as "couldn't read" in the tool (`review_hosted_unread_read`, `reviews hosted-unread`) and on the PR page, for the review agent to record by hand. No AI or API key runs in the controller. Each case also becomes a parser fix with a test.
- **Why:** an unread review used to hold its lane with nothing a person or agent could act on.
- **Origin:** b8f35df7 (11 Dec 2026).
- **Pinned by:** `internal/reviewexec/hosted_unread_comments_test.go`: `TestReadUnreadHostedShowsTheRawReview`; `internal/reviewruntime/hosted_unread_comments_test.go`.

### B09 Every controller fault carries a plain-lookup triage bundle

- **Rule:** a `controller_fault` report shows, on its health issue and in its alert, GitHub's and CodeRabbit's last answers for that PR, deploys in the last 24 hours, the same fault earlier this week, matching log lines and a one-line likely cause. Plain lookups only, no AI.
- **Why:** each fault otherwise started with the same manual digging.
- **Origin:** e2ffc953 (11 Dec 2026).
- **Pinned by:** `internal/instancehealth/instancehealth_test.go`: `TestControllerFaultReachesOperatorsFromAnyProject`.

### B10 Auto-restack is off by default and silent on success

- **Rule:** [Auto-restack (historical donor)](https://github.com/FireController-FireDevOps/FireController/blob/61b501b1c5a3d5cffe3a6996a0588eca085c2782/docs/review-source.md#auto-restack) defaults to off, and instance off overrides a project opt-in. A pass already preparing checks the live switch before pushing. Off restores ordinary moved-parent notices and suppresses restack conflict wording. When enabled, every queued PR whose parent moved or merged is restacked, parents first, while it still owes a review or a PR owing a review waits behind it. Stacked PRs whose parent moved or merged get the parent merged into their branch (never rebased: a rebase dropped #163 commits on 12 Dec 2026) and are pushed with a lease (the PR is never merged, never over someone else's commits; PRs under review, with pending fixes or freshly pushed are skipped). A clean restack sends nothing. Only a conflict (or a restack failing for an hour) on a PR whose review is blocked reaches its owner, through that PR's one `review_blocked` notice worded as a conflict, on the B02 schedule. Never a health issue or banner entry.
- **Why:** Ben: it is a notice that review is blocked, not stack staleness; a PR that keeps changing must not spam its owner.
- **Origin:** auto-restack commit (12 Dec 2026). The next-in-line-only rule (62bfccee, to spare CI on the runners then shared with FireMUD) stranded #140, #163 and #143 three ways the same day; Ben approved replacing it with restack-all on 12 Dec 2026 now that FC has its own runner pool (one CI run per stale slice).
- **Pinned by:** `internal/reviewexec/restack_test.go`: `TestRestackOnlyAConflictBlocksTheOwner`; `internal/reviewworkspace/restack_test.go`.

### B11 A stale review request is replaced or reported, never silently rebound

- **Rule:** a review request stays pinned to its exact head. A queued, undispatched automatic request whose PR head moved is cancelled as soon as the PR's metadata read shows it, and the scheduler asks for the current head. An explicit request is never moved or cancelled for a new head; it ends held `target_changed` at preparation and its requester is told once to ask again.
- **Why:** a request authorizes one comparison (overrides, quota baselines and markers are bound to it); waiting for its turn lost the lane's slot, and stale explicit requests went unnoticed.
- **Origin:** pinning 61e982b4 and e3e52656 (1-2 Nov 2026); retire and notice added 12 Dec 2026.
- **Pinned by:** `internal/reviewexec/moved_head_retire_test.go`: `TestMovedHeadRetiresOnlyQueuedAutomaticRequests`; `internal/instancehealth/instancehealth_test.go`: `TestStaleExplicitRequestTellsItsRequesterOnce`.

### B12 Wake enrollment without a manager step (historical donor)

- **Current release:** an instance administrator approves the worker's exact self-claim. Run one helper for each selected project and host. Follow the [current wake enrollment procedure](worker-wake.md).
- **Historical donor rule:** a worker's own Codex wake claim did not need manager opt-in, and one manager login covered every managed project on that machine. A location claimed for a worker by another worker was not served. Worker rename needed the same write access as worker creation.
- **Origin:** manager opt-in added in 26f35964 (10 Dec 2026); the donor removed it on 12 Dec 2026.

### B13 Watched branches are picked at project setup, never derived

- **Rule:** the branches whose head CI raises a `branch_ci_failed` health alert are each project's own explicit list, picked at project setup (usually `main` and `develop`) and changed only by a project writer. Nothing is added automatically, for example from the base branches of queued PRs.
- **Why:** FireController is generic: each project decides which of its branches matter, and a derived list would watch branches nobody chose.
- **Origin:** Ben, 12 Dec 2026, after FireMUD develop broke unnoticed.
- **Pinned by:** `internal/instancehealth/branch_ci_test.go`: `TestWatchedBranchCIAlertsOperators`.

### B14 Hosted dispatch is serial until CodeRabbit confirms the run, then moves on

- **Rule:** automatic Hosted dispatch starts nothing else until CodeRabbit has visibly started the current review (its check run or progress comment for that review's trigger), so the front PR gets the slot on a one-per-hour plan. Once it is confirmed running, the next PR in queue order may ask whether another review can start. A stated CodeRabbit cooldown on any Hosted request of the project holds the whole lane until it ends; a chat cooldown holds every lane on the account and its stopped request retries by itself afterwards.
- **Why:** paid and trial plans allow more than one review at a time; serial one-at-a-time reviews waste them, while a one-per-hour plan must not spam allowance queries.
- **Origin:** Ben, 12 Dec 2026.
- **Pinned by:** `internal/reviewexec/hosted_confirmed_running_test.go`: `TestHostedLaneStaysSerialUntilFrontRunIsConfirmed`, `TestHostedCooldownHoldsTheWholeLane`, `TestHostedChatCooldownHoldsTheLaneThenRetriesTheStoppedFront`; `internal/reviewexec/reservation_scope_test.go`: `TestReservationScopeHostedConfirmedRunReleasesAccount`.

### B15 One request provisions a worker and queues its chat

- **Rule:** a manager can create a worker, set its role, assign a new or existing job and request a Codex or Claude Code chat with one idempotency key. The launch happens on an opted-in host.
- **Why:** handing off work is routine, and a worker, job, role and chat request should not require separate setup calls.
- **Origin:** Ben, 12 Dec 2026.
- **Pinned by:** `internal/jobs/worker_spawn_test.go`: `TestWorkerSpawnProvisionClaimAndReplay`, `TestWorkerSpawnExistingJobGuardAndReassignmentBeforeLaunch`.

### B16 Full race is the default at the front and on protected branches

- **Rule:** a same-repository PR whose base is another PR branch (a middle stack PR, ready or draft) runs the light checks (source/browser, packaged qualification, container, Windows smoke) with no race and no macOS, and reports `stack-validate`. Every PR into `main` or `develop`, every fork PR and every `develop` and `main` push run all twelve race shards and macOS. The required `validate` check on a main-bound PR requires full race on its merge. Qualifying documentation-only pushes can skip race and native smoke; qualifying documentation-only middle-stack PRs can also skip packaged qualification and Windows smoke. [CI selection](../tools/ci/README.md#go-race-scope) defines eligibility.
- **Why:** each PR is raced in full once it reaches the front, before it can merge, so racing it earlier in the stack repeats the same work; `develop` and `main` pushes still catch anything a light run misses.
- **Origin:** Ben approved changed-package race on 12 Dec 2026 and replaced it with no race on middle PRs on 18 Dec 2026, because changed-package race still ran nearly the whole suite. On 19 Dec 2026 Ben approved front-full, middle-light for the stack; the deepest-PR full run was dropped because it needed a write-token default-branch workflow that `main` keeps report-only.
- **Pinned by:** `tools/ci/test_validate_ci.py` `test_light_mode_is_limited_to_verified_stack_pr_shape`; `tools/ci/test_development_checks.py` exercises the required validation gate.

### B17 A proven-ended CLI attempt releases its PR when its capture cannot be decoded

- **Rule.** FireController releases the PR reservation after durable process-exit proof and a definitive decoder refusal on the original retained bytes. It keeps the raw capture, original accounting and an audit of the settlement. A transient read refusal keeps the hold. The settlement grants zero review credit.
- **Origin.** Ben, 12 Dec 2026.
- **Pinned by.** `TestUnreadableCLISettlementRequiresExitAndPreservesCustody` and `TestCLICaptureRecoveryDistinguishesDecoderAndReadRefusals`.

### B18 Oversized PRs hold before a review attempt

- **Rule:** automatic Hosted and CLI selection holds a PR above the project file ceiling as **Too many files** before creating a review attempt. A comparison at or below the ceiling is eligible again under the ordinary checks. The [historical donor review-execution contract](https://github.com/FireController-FireDevOps/FireController/blob/61b501b1c5a3d5cffe3a6996a0588eca085c2782/docs/review-execution.md) describes its explicit per-request override. This checkout’s [review execution](review-execution.md) describes the current project ceiling; it does not promise that override.
- **Why:** operators should see the size hold before automatic review work is spent.
- **Origin:** Ben, 12 Dec 2026.
- **Pinned by:** `internal/reviewexec/file_limit_override_test.go` checks both lanes, zero attempts, selection at the cap, a smaller comparison after a push and the explicit override. `webapp/src/review-fronts.test.ts` checks the label while a later PR is up next.

### B19 A person-facing job blocker alerts the job creator

- **Historical donor rule:** a newly recorded person or text blocker on actionable work sends one inbox notice to the creator or, if the creator cannot be notified, the project contact. The worker who set the blocker is excluded. Dependency-only waits stay quiet. Repeated edits share the owned-condition schedule in B02. Clearing the last person-facing blocker, parking or completing the job withdraws its pending notice.
- **Current checkout:** person and text blockers create no automatic notice or reminder. Send an explicit inbox message to the responsible person; see [blocker notices](job-state.md#blocker-notices).
- **Why:** a worker waiting for a decision can go idle while the person who can unblock it remains unaware.
- **Origin:** Ben, 12 Dec 2026.
- **Pinned by (historical donor):** `internal/instancehealth/job_blocker_test.go`: `TestJobBlockerNotices`.

### B20 Health has its own tab

- **Rule:** the [Health tab (historical donor)](https://github.com/FireController-FireDevOps/FireController/blob/61b501b1c5a3d5cffe3a6996a0588eca085c2782/docs/instance-health.md#access) defaults to open issues and keeps All issues and Resolved in the URL. An issue has a copyable agent handoff. Resolution needs write access and a note.
- **Why:** the operator can inspect and hand off a fault when the coordinating agent is unavailable.
- **Origin:** Ben selected options 1A and 2A on 12 Dec 2026.
- **Pinned by:** `webapp/src/health-page.test.tsx` checks visibility in any project, URL filters, details, handoff and writer controls.

### B21 Retiring a worker hands pending messages to the retirer

- **Historical donor rule.** Retirement transfers pending incoming messages to the acting worker, or to the project contact when the caller has no worker. Unread and seen-but-unacknowledged messages arrive unread and each emits a new incoming event. Acknowledged history stays with the retired worker. Retirement requires project write.
- **Current checkout.** Unacknowledged incoming messages block retirement and must be handled explicitly before retrying. See [the current retirement procedure](worker-retirement.md#clear-unfinished-work-first).
- **Why.** Pending coordination needs a new owner when a worker retires.
- **Origin.** Ben selected option B on 12 Dec 2026.
- **Pinned by (historical donor).** `TestWorkerRetirementForwardsPendingMessagesAndWakesRetirer` and `TestWorkerRetirementForwardsControllerNoticeToProjectContact`.

### B22 Restore proof and offsite batch wait for each other

- **Rule.** The second service waits before allocating scratch and gets its full active-run budget afterward. A running proof or a batch queued behind it leaves deploy free to take its existing locks and prune helper releases.
- **Why.** Restore scratch and offsite staging use the same volume. Their overlap can consume the batch's required headroom before any destination receives a backup.
- **Origin.** 12 Dec 2026 offsite headroom failure.
- **Pinned by.** `test_proof_waits_for_batch_before_allocating_scratch` and `test_batch_waits_for_proof_but_deploy_can_switch_and_prune` in `tools/restore-proof/test_restore_proof.py`.

### B23 Claude.ai routine wakes coalesce per worker

- **Rule.** Routine workers get one automatic wake for a burst, with a live per-worker minimum interval that defaults to 15 minutes. Events arriving during the hold join the next wake. [Worker wakes (historical donor)](https://github.com/FireController-FireDevOps/FireController/blob/61b501b1c5a3d5cffe3a6996a0588eca085c2782/docs/worker-wake.md#routine-wake-interval) owns the contract.
- **Why.** Each routine wake can spend a Claude turn.
- **Origin.** Ben, 12 Dec 2026.
- **Pinned by.** `TestRoutineWakeCoalescesAndUsesLiveInterval` and `TestRoutineWakeFailureKeepsCursor` in `tools/wake/notifier_test.go`.

### B24 Review dispatch holds stop new provider work

- **Historical donor rule.** The [dispatch settings](settings.md) gate new Hosted allowance queries and review posts and new CLI provider processes, including work already preparing. An instance hold vetoes a project override. Existing Hosted requests and running CLI attempts can settle.
- **Current checkout.** There is no dispatch-hold control; see the availability boundary in [operator settings](settings.md). Feature-specific controls are not substitutes for these holds.
- **Origin.** Ben approved the live settings slice on 12 Dec 2026.
- **Pinned by.** `TestDispatchHoldBlocksSelectionReservationAndAdmission`, `TestObserveHostedAllowanceStopsPreparingBeforeNewQuery`, `TestObserveHostedAllowanceRecoversIssuedQueryAfterPreparationCancelled`, and the dispatch-hold cases in `TestHostedDriverFinalGuardsPreventReviewPOST` and `TestCLIDriverFinalGuardsPreventProcessStart`.

### B25 Optional review facts sit below the desktop slots

- **Rule:** the desktop [review fact strip](browser-experience.md#default-delivery-homepage) gives optional content full-width lines below the slots and keeps Diff, CI and Merge aligned across rows.
- **Why:** an observation on one row should leave its PR facts aligned with the rest of the queue.
- **Origin:** 3d76ddd50 (13 Dec 2026).
- **Gap:** local Chromium measured the layout with and without the observation badge. The committed row snapshot checks visible text and has no geometry assertions.

### B26 Worker chats start in the project's main checkout

- **Rule:** [worker spawn and manual launch (historical donor)](https://github.com/FireController-FireDevOps/FireController/blob/61b501b1c5a3d5cffe3a6996a0588eca085c2782/docs/worker-wake.md#spawn-a-worker) open Codex and Claude Code in the host's configured main checkout for that project. The spawned worker creates its own worktree from there when editing the repository.
- **Why:** the Codex app groups chats by their launch directory, and workers still need isolated edits.
- **Origin:** Ben, 13 Dec 2026.
- **Pinned by:** `tools/wake/worker_spawn_test.go`: `TestWorkerLaunchHostDelivery`; `internal/jobs/worker_spawn_test.go`: `TestWorkerSpawnProvisionClaimAndReplay`.

### B27 Inbox reminders use the worker's existing wake

- **Rule.** Revisit pending inbox messages after an hour and every four hours thereafter. Coalesce reminder and arrival attention into one wake and build the digest at delivery. The acting worker’s CLI and MCP inbox lists start with the same pending summary line. [Worker wakes (historical donor)](https://github.com/FireController-FireDevOps/FireController/blob/61b501b1c5a3d5cffe3a6996a0588eca085c2782/docs/worker-wake.md#wake-rule) owns the wake contract.
- **Pinned by.** `TestInboxReminderCoalescesAndStopsOnAcknowledgment`, `TestWakeDigestUsesCurrentPendingInboxAndGroupsNotices`, `TestRemoteConnectorEvents` and `TestPendingInboxDefaultsFindUnhandledBehindHandledHistory`.

### Reports clear on read and questions stay open until resolved

- **Rule (historical donor).** A recipient's [worker report](https://github.com/FireController-FireDevOps/FireController/blob/61b501b1c5a3d5cffe3a6996a0588eca085c2782/docs/local-api.md#durable-messages) clears when the bound recipient opens it with write access. Questions remain pending until the recipient answers in the thread or closes them as obsolete with a reason. Bulk receipt operations skip open questions. The inbox and wake summaries count open questions separately. In this checkout, [durable message reads](local-api.md#durable-messages) leave seen and acknowledgment state unchanged. Use the explicit receipt action for the state you intend to change.
- **Origin.** Ben, 13 Dec 2026.
- **Pinned by.** `TestMessageKindLifecycle` and `TestMCPMessageKindRoundTrip`.

### B28 Schema changes made a fresh managed backup due at startup (historical donor)

- **Rule (historical donor).** A schema version mismatch in the newest retained managed bundle advances the local schedule to startup. The [offsite batch (historical donor)](https://github.com/FireController-FireDevOps/FireController/blob/61b501b1c5a3d5cffe3a6996a0588eca085c2782/docs/offsite-backups.md#coordinated-destinations) reports `unchanged` when version mismatch prevents it from selecting a new source. This checkout’s [managed schedule](backups.md#managed-scheduling-and-retention) preserves a future due time on restart when the current generation and configuration are unchanged; a schema change alone does not make the backup immediately due.
- **Why.** A schema-changing deploy can leave the newest local bundle incompatible until the next scheduled snapshot.
- **Pinned by (historical donor).** `TestManagedRestartAdvancesDueTimeForRetainedSchemaChange` and `TestBatchSkipsStaleSchemaUntilFreshBackupArrives`.

### Deploy requests a safe stop for running backups

- **Rule.** A deploy that needs [backup custody (historical donor)](https://github.com/FireController-FireDevOps/FireController/blob/61b501b1c5a3d5cffe3a6996a0588eca085c2782/docs/backups.md#coordinated-storage-phases) requests cooperative cancellation by default. A stopped backup records `cancelled_by_deploy` and keeps verified copies and its next scheduled run. Only when deploys have starved an offsite destination (last attempt cancelled by deploy and no verified copy in the last 6 hours) does deploy wait for the scheduled batch to try all destinations within its ordinary bounds. Deploy proceeds only after acquiring both custody locks.
- **Origin.** Ben, 13 Dec 2026. `89eeb000b` moved custody before bulk receipt and image import. `0c9d023c7` separated the earlier finite custody waits, and `69beb6b4c` removed the deadline from the host deploy queue.
- **Pinned by.** `TestDeployCancelsOffsiteAtSafePoint`, `TestDeployCancelsManagedCreationAndKeepsPreviousSuccess` and `test_deploy_requests_cooperative_cancellation_before_bulk_receipt`.

### B29 The merge gate explains review holds

- **Rule.** The [GitHub merge gate](github-merge-gate.md#what-the-signal-proves) names the front PR and its specific review hold in the published status, including when the final recheck finds the hold.
- **Why.** A generic failure gives the PR owner no way to tell whether the current comparison needs review or existing review work is still pending.
- **Pinned by.** `TestMergeGatePublishesSpecificReviewHold`.

### B30 The merge gate uses retained review lane completion

- **Rule.** A new head or base preserves the [merge gate's review lane completion](github-merge-gate.md#what-the-signal-proves). Required lanes must be finished or explicitly closed, and pending review work still holds the gate.
- **Why.** Updating the comparison does not reopen reviews that the queue already shows as done.
- **Origin.** Ben, 13 Dec 2026.
- **Pinned by.** `TestMergeGateUsesLaneCompletionAcrossComparisonChanges`.

### B31 The merge gate checks review lanes and native CI

- **Rule.** The [merge gate](github-merge-gate.md#what-the-signal-proves) evaluates a front PR's review lanes by PR number and selects native CI for the verified test merge or the existing exact-head fallback when that merge has no other results. The linked gate contract governs those selection rules and the passing-status requirements. When front PRs share a test-merge SHA, a single GitHub status reports their combined result.
- **Why.** The gate follows review progress in the queue and the native CI result for the comparison GitHub may merge.
- **Origin.** Ben, 13 Dec 2026.
- **Pinned by.** `TestMergeGatePublishesOneStatusForSharedTestMerge` and `TestMergeGateJudgesOnlyTheFrontPROnItsOwn`.

### Typed job waits and missing work

- **Current release:** [typed blockers](job-state.md#typed-blockers) clear by identity. When the last wait clears and a blocked job returns to active, FireController emits `job.ready` for its current assignee, if it has one. This is not an inbox message and does not wake a native incoming-message wait.
- **Historical donor behavior:** the ready transition sent an inbox notice, and overdue launch receipts and quiet jobs used owned notices and a separate stuck-work display. This release does not run a quiet-work monitor or send quiet-work notices; see [quiet work](job-state.md#quiet-work).
- **Origin:** Ben, 13 Dec 2026. Job dependencies originated in `c737523da`, creator notices in `3a8fdd6f9`, stuck-work visibility in `a375cfd00` and worker launches in `9a57d1a98`.

### B32 The contact feed covers watched-branch CI and verified queued merges

- **Rule.** The project contact receives red and changed watched-branch CI and verified queued merges into watched branches when the [contact feed](project-roles.md#contact-feed) is enabled. Quiet delivers to the inbox without starting or re-arming a wake. Existing recipients take precedence for the same event.
- **Pinned by.** `TestWatchedBranchCIAlertsOperators`, `TestContactMergeUsesVerifiedBaseAndPreservesExistingDelivery`, `TestQuietContactFeedIsReadableWithoutWakeDebtAndDoesNotHideUrgentTraffic`, `TestHostWakeAttention` and `TestRemoteConnectorEvents`.

### Chat lifecycle notices go to the project contact

- **Rule.** When a retiring or restoring worker has a wake location outside the host helper's chat archive support, FireController [notifies the active project contact (historical donor)](https://github.com/FireController-FireDevOps/FireController/blob/61b501b1c5a3d5cffe3a6996a0588eca085c2782/docs/worker-retirement.md#chat-lifecycle-notice) with the exact wake kind and target. A worker never receives this notice about its own transition.
- **Pinned by.** `TestWorkerChatLifecycleNotifiesContact`.

### Retiring a worker archives its local Codex chat

- **Rule.** The [host helper (historical donor)](https://github.com/FireController-FireDevOps/FireController/blob/61b501b1c5a3d5cffe3a6996a0588eca085c2782/docs/worker-retirement.md#host-chat-archive) archives the retired worker's local Codex chat with a host-wake claim once active workers no longer claim it. Restoring the worker unarchives the chat if the helper archived it and the wake claim still matches.
- **Origin.** Ben, 13 Dec 2026. `34d22adef` introduced guarded retirement. `1a8fd0d19` made wake delivery reopen archived Codex chats.
- **Pinned by.** `TestCodexRetirementAndRestoreAcrossPolls`.

### Pending review results lead the lane status box

- **Rule.** When a [review lane](browser-experience.md) has a pending execution count and no current status, adjudication or fixes label, the first line shows the awaiting-result count and the second line shows the round allowance and its details.
- **Origin.** Ben, 13 Dec 2026.
- **Pinned by.** `webapp/src/review-three-line-pill.test.tsx` checks a verified Hosted request after it starts running.

### B33 Historical donor: derived-data backfills run online after startup

- **Historical donor rule:** a schema step adds schema and a pending marker only. Filling derived data for existing rows runs after the daemon serves, in short resumable batches that share the writer with live traffic, and readers fall back to the source rows for keys not yet covered. Startup refuses a pending backfill the binary does not know.
- **Separate comparison-schema contract:** installing or repairing the comparison ledger runs its backfill in one exclusive startup transaction under the [per-domain migration budget](hosting.md#startup-schema-migrations). A failed retry starts the domain from the beginning; it cannot resume a partial result. See [the comparison ledger contract](reviews.md).
- **Current route-policy schema contract:** installation backfills receiving-route facts from retained route authority before the daemon can serve. Failure rolls back the installation and blocks serving until it succeeds. See [the routing contract](review-routes.md#source-and-receiving-authority).
- **Why:** a migration that walked all review history took ~9 minutes on 4 Dec 2026, overran the pod's 30 s per-domain startup deadline and caused an outage that rollback could not fix.
- **Origin:** this change (19 Dec 2026), job_771d4e59.
- **Pinned by (historical donor):** [`internal/core/backfill_test.go`](https://github.com/FireController-FireDevOps/FireController/blob/61b501b1c5a3d5cffe3a6996a0588eca085c2782/internal/core/backfill_test.go): `TestBackfillLargeHistoryRunsOnlineAndReadsStayCorrect`, `TestBackfillResumesFromCursorAfterRestart`, `TestCheckBackfillsFailsClosedOnUnknownMarkers`; [`cmd/fcd/migrate_test.go`](https://github.com/FireController-FireDevOps/FireController/blob/61b501b1c5a3d5cffe3a6996a0588eca085c2782/cmd/fcd/migrate_test.go): `TestMigrateRefusesUnknownPendingBackfill`.

### B34 Lock-capable deploys hand over without a gap

- **Rule:** when both images support the daemon lock, a deploy starts the new instance beside the old one. The new fcd holds requests, runs its read-only startup checks and reports ready, then waits for the daemon lock. The old fcd releases the lock when it exits, after a 1 s `preStop` while the ingress drops it. Requests reaching the successor are held for up to 30 s. If still waiting, they receive a retryable 503 with `Retry-After: 1`. Only one daemon ever has the database open ([zero-gap handover (historical donor)](https://github.com/FireController-FireDevOps/FireController/blob/61b501b1c5a3d5cffe3a6996a0588eca085c2782/docs/hosting.md#zero-gap-handover)). A rollout whose target or running image lacks the lock uses `Recreate`, which stops the old instance before starting its replacement and can temporarily refuse requests. A schema change whose rehearsed migration exceeds 5 s is refused unless the operator accepts the pause.
- **Why:** the 19 Dec 2026 deploy of 8da92daf had a 13 s gap of 502 and 503 responses while the old pod stopped and the new one started.
- **Origin:** Ben, 19 Dec 2026, job_e64bf13a.
- **Pinned by (historical donor):** [`cmd/fcd/handover_test.go`](https://github.com/FireController-FireDevOps/FireController/blob/61b501b1c5a3d5cffe3a6996a0588eca085c2782/cmd/fcd/handover_test.go): `TestSuccessorWaitsForDaemonLockAndServesHeldRequests`, `TestHandoverGateReportsReadyOnlyAfterPreflightAndHoldsRequests`; [`tools/deploy/test_kubernetes.py`](https://github.com/FireController-FireDevOps/FireController/blob/61b501b1c5a3d5cffe3a6996a0588eca085c2782/tools/deploy/test_kubernetes.py): `test_first_lock_image_rolls_by_recreate_then_enables_handover`, `test_handover_strategy_rolls_beside_the_old_pod_without_patching`, `test_rollback_to_an_image_without_the_lock_stops_the_old_pod_first`, `test_running_image_without_the_lock_is_never_run_beside`; [`tools/deploy/test_deploy.py`](https://github.com/FireController-FireDevOps/FireController/blob/61b501b1c5a3d5cffe3a6996a0588eca085c2782/tools/deploy/test_deploy.py): `test_slow_schema_change_refuses_before_helpers_or_rollout`; [`cmd/fcd/handover_test.go`](https://github.com/FireController-FireDevOps/FireController/blob/61b501b1c5a3d5cffe3a6996a0588eca085c2782/cmd/fcd/handover_test.go): `TestSchemaChangeValidatesSourceAfterServing`.

### B35 Routing a finding out of a PR releases that PR's merge gate

- **Rule:** the [merge gate](github-merge-gate.md#what-the-signal-proves) holds a PR on open work routed to it, not on work routed out of it. An unassigned route, the default when no fixing PR is obvious, stays visible as backlog and in readiness's `unassigned_routes_pending` warning but does not hold its source PR, the same as a route assigned to another PR.
- **Why:** routing exists so a finding can leave its source PR. On 19 Dec 2026 #203 was held by its own 90 unassigned routes while assigning them anywhere would have released it.
- **Origin:** Ben, 19 Dec 2026 ("route if still needs fixing; unassigned is normal/default").
- **Pinned by:** `TestMergeGateUsesLaneCompletionAcrossComparisonChanges` (outbound unassigned and assigned routes pass; the receiving PR is held).

### Back from PR review history resumes the queue's reading position

- **Rule.** A fresh load, reload or explicit link follows the [review queue fragment](browser-experience.md#refresh-and-reading-position). Back and Forward keep the position saved for that history entry.
- **Origin.** Ben, 13 Dec 2026.
- **Pinned by.** `TestPackagedBrowserSmoke`, at `review-history-back-scroll` and `reload-head-position`.

### The queue merge control follows GitHub state after reviews close

- **Rule.** A project writer can merge a clean queued PR or arm and disarm GitHub auto-merge after its [review closes](review-workspace.md). The control applies to every base branch. A merged row retains its merged badge and timestamp, when known, without a redundant disabled merge control. A known GitHub refusal greys out the matching action and explains why on hover. Unknown credential access leaves the control available.
- **Origin.** Ben, 13 Dec 2026.
- **Pinned by.** `TestPullMergeRouteRequiresWriteAndClosedReviews`, `TestPullMergePersistsSourceAndFallsBackOnlyWhenClean`, `TestMetadataPairReportsOnlyKnownMergeActionRefusals` and `webapp/src/review-scheduling.test.tsx`.

### A running Hosted review survives source movement

- **Rule.** A confirmed running review stays visible on its original head through parent movement, head movement and restart. After local abandonment it is shown as Abandoned, distinct from a pending review or a verified provider stop. A readable result or proven provider stop replaces its pill. If a later CodeRabbit check on the same PR succeeds and its review is imported, the still-running older check is shown as Ended without result and releases its lane. A later result can still replace the ended pill and earn its original round. A running check with a late result is informational. A validated late result earns its granted round and contributes to taper even after restacking, with one credit for an original request and its replacement.
- **Origin.** Ben, 13 Dec 2026, after FireController PR #174. In FireController #174, check 150976203550 stayed in progress on `9bc05bb` after check 150999706536 succeeded on `b770ece` and review 6318905701 was imported. On FireController #173, checks 150944546255 and 150968086711 demonstrate the same-head sequence on `53f61712`. FireMUD #3544 check 150280129862 explicitly concluded `cancelled`, which proves that the original provider check stopped.
- **Pinned by.** `TestStuckHostedActiveAlertsAfterAnHour`, `TestRecoverHostedUnpublishedTriggerSupersededByNewHead`, `TestExternalHostedAbandonedLateOriginalHeadPreservedOnce`, `TestHostedOldRunningCheckEndsAfterNewerImportedReview`, `TestHostedNewerExternalPublicationReleasesActiveReservationAndKeepsLateCredit` and the abandoned Hosted attempt case in `webapp/src/review-three-line-pill.test.tsx`.

### The CI pill uses one required-check window

- **Rule.** The [CI pill (historical donor)](https://github.com/FireController-FireDevOps/FireController/blob/61b501b1c5a3d5cffe3a6996a0588eca085c2782/docs/review-ci.md#queue-timing) shows queued time from the observed push and running time from the first required job start. Its estimate uses successful windows from the same required set and gate branch. Thin history omits the estimate. Missing timing evidence leaves the pending label available. The pill retains the branch and fits the existing phone cell.
- **Origin.** Ben, 13 Dec 2026.
- **Pinned by.** `TestRequiredCITimingUsesSelectedRequiredJobs`, `TestCITimingUsesRecentDistinctMatchingSamplesAcrossRestart` and the elapsed-time cases in `webapp/src/review-queue-presentation.test.tsx`.

### Delivery and Review queue have separate tabs

- **Historical donor rule.** [Delivery](browser-experience.md#default-delivery-homepage) shows worker and job lanes. Review queue opens the standalone queue. Both use the shared project shell, merge-head hero and notices. Existing queue fragments on Delivery redirect to the matching queue position.
- **Current checkout.** The project root opens Jobs; Reviews and Project Map are separate navigation entries. There is no Delivery tab or merge-head hero. See the [current browser implementation status](browser-experience.md#implementation-status).
- **Origin.** Ben, 14 Dec 2026.
- **Pinned by.** `TestPackagedBrowserSmoke` checks navigation and absence of worker lanes on queue reload. The review archive browser fixture checks legacy fragments.

### Historical donor: routed findings reach the receiving PR's worker

- **Historical donor rule.** A finding routed to a PR sends that PR's review worker an inbox message when it is routed and again when it is accepted without a fix, even when that PR's own review lanes are closed and even when the worker made the change itself. See [PR inbox notifications](review-notifications.md#following-and-delivery).
- **Current checkout.** Routing records the route event but sends no implicit worker message. If someone needs to act, notify them explicitly. See [the current routing contract](review-routes.md#source-and-receiving-authority).
- **Origin.** Ben, 18 Dec 2026 (PR #206 showed an incoming finding after its Hosted rounds were used up, and nothing told its fixer).
- **Pinned by (historical donor).** `TestIncomingRouteNotifiesReceivingPRWorker`.

### Queue rows keep their height on phones

- **Rule.** After a new commit, each lane keeps the previous head's progress box, dimmed, until the new head's progress arrives. On phones the CI pill drops "Required" and the branch (the hover detail keeps both), and each lane shows only its latest 3 review tiles; the run count and Review history cover the rest. Scroll anchoring stays on.
- **Origin.** Ben, 18 Dec 2026 (PR rows jumped on mobile when lane boxes, CI wording and a fourth tile came and went).
- **Pinned by.** `review-progress.test.tsx` (stale box) and the queue strip test in `review-queue-presentation.test.tsx` (CI wording markup). The 3-tile cut is CSS in `review-queue.css`, checked at 390 px with the row-shift fixture replay.

### Edit popups open as a centered dialog

- **Rule.** Every Scheduling edit popup on a PR row and the queue's Scheduling menu (Pause reviews, Close, Hosted, CLI, Scheduling) opens as one square-cornered centered dialog over a lightly dimmed page, the same wherever its button sits, on desktop and phones. A PR's dialogs open with a header naming the PR the way its row heading does. The page behind it is locked and does not move. On phones the dialog takes the full width so it fits without an inner scrollbar. Tapping the dimmed page or pressing Escape closes it.
- **Origin.** Ben, 18 Dec 2026 (on phones the anchored popups were cut off or needed inner scrolling depending on where the row sat, and the page could shift).
- **Pinned by.** The dialog markup check in `review-scheduling.test.tsx`. Placement and the scroll lock are CSS and checked at 390x844 and 1440x900 with the queue fixture, buttons near the top and the bottom.

### Single PRs sit above every stack without Priority

- **Rule.** In Auto, a proven single PR (based on the delivery branch, with no children) always sorts above every stack that has no Priority, including a stack that can't be placed (for example its parent was closed). A Priority flag still moves its stack above ordinary singles. Stacks that can't be placed keep their place relative to the other ordinary stacks.
- **Origin.** Ben, 20 Dec 2026 (new single PRs #3586 and #3587 sat below a stack frozen by its closed parent).
- **Pinned by (historical donor).** [`internal/reviews/queue_topology_components_test.go`](https://github.com/FireController-FireDevOps/FireController/blob/61b501b1c5a3d5cffe3a6996a0588eca085c2782/internal/reviews/queue_topology_components_test.go): `TestTopologySinglesLeadEveryStackWithoutPriority`.
