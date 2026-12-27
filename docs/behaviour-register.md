# Behaviour Register

**In short:** behaviours the user (the person who runs this project) decided, each pinned to the test that protects it. A change that breaks or removes one of these tests, or the behaviour it pins, needs their OK first. Name the entry when asking.

This is a lighter cousin of FireMUD's ADRs: one short entry per decided behaviour, no review metadata. [Design decisions](decisions.md) records architecture; this page records product behaviour that agents have broken or removed before. The owning design document still holds the full contract.

## How to add an entry

Add an entry when an approved pull request establishes or changes a behavior, including when it records a decision the user made. Make register changes through pull-request review under the owning design process; existing authorization requirements still apply. Keep it to: what the rule is, why, the origin commit, and the test that pins it. If no test pins it, write `Gap` and say what is unpinned; do not write a large test just to fill the field. Retire an entry only with the user's OK, and say which commit replaced it.

## Ideas the user turned down

Don't build or suggest these again unless the user raises them or important new facts change the answer.

- Review rounds that cover only the fixes or only the changed lines (12 Dec 2026). The user wants full rounds.
- A delay or quiet period before `develop` CI starts after a push (Dec 2026).
- Before v1, support for old versions beyond what our own setup needs (12 Dec 2026). Reject review findings that ask for it.
- One switch that holds every wake and phone alert for a while (built 22 Dec, removed 23 Dec 2026). [Pausing a worker](worker-pause.md) stays.

## Entries

### B01 Hosted reply wait backs off, then re-asks once

- **Rule:** when a CodeRabbit allowance query gets no reply in time, the lane holds `hosted_allowance_reply_pending` and rechecks without reposting on a 2, 5, 10, 20, 30 minute backoff (the last step repeats, and no check passes the wait's end). The first wait lasts 10 minutes; a silent query is then re-asked once and the re-ask waits 30 minutes. Holds older than 2 hours are not picked up. A reply attributed to the waiting query files one replacement request; a stated cooldown defers it. The first unanswered deadline files the single re-ask replacement (`no_reply_reasked`); a second unanswered deadline records `no_reply` without another replacement and reminds the PR's owner (B02). The chain is capped at 3.
- **Why:** CodeRabbit answers late under load. Without the wait a lane stalls forever; without the backoff and cap it reposts queries in a loop.
- **Origin:** 11b39a9f (3 Dec 2026), wrongly removed in c291fe4c, restored in e97163c2 (11 Dec 2026).
- **Pinned by:** `internal/reviewexec/hosted_reply_wait_schedule_test.go`: `TestHostedReplyWaitScheduleIsBensDesign` (steps, 2 hour window, chain cap, 10 and 30 minute waits by value); `internal/reviewruntime/hosted_reply_wait_test.go`: `TestHostedReplyWaitRechecksWithoutRepostAndFilesOneReplacement`, `TestHostedReplyWaitEndsOnHeadChangeDeadlineAndAbandon`, `TestHostedReplyWaitHonoursStatedCooldown`, `TestHostedReplyWaitIgnoresReplyAfterNewerCommand`.

### B02 Blocked work reminds its owner: at once, 1 hour, then every 4 hours

- **Rule:** a review lane blocked on a PR (an owned condition) sends its owner a notice when it opens, a reminder an hour later, then one every four hours. It never escalates to the operator and never turns critical. It clears silently.
- **Why:** the owner is the one who can unblock it; operator escalation of agent work waits was noise.
- **Origin:** 9c903ab6 (9 Dec 2026); 24 hour escalation removed in a375cfd0 (11 Dec 2026).
- **Pinned by:** `internal/instancehealth/instancehealth_test.go`: `TestBlockedReviewRemindsOnlyTheOwner`.

### B03 The health banner shows real faults only

- **Rule:** the health list, banner and phone pushes show real faults. Agent work waits (owned conditions) stay off them. The opt-in, non-critical "stuck work" line includes eligible front-of-queue PR waits, stalled reviews and overdue job or launch conditions. Platform faults show on every project page to those who may see them; stuck work shows only on its own project's pages, to its readers. On phones the Notices button carries the number of notices in its panel, fills only while one is new to that device, and is absent when there are none. A bad restart leaves the banner after an hour without another; the Health page keeps it.
- **Why:** a banner full of normal waits hides the faults that need the user.
- **Origin:** a375cfd0 (11 Dec 2026); project scoping, the user 20 Dec 2026 ("same user" sees platform alerts everywhere; stuck jobs are not platform alerts); the number and fill, the user 24 Dec 2026 (a filled button with nothing to act on behind it).
- **Pinned by:** `internal/instancehealth/instancehealth_test.go`: `TestFaultStopAlertsOnlyForRealFaults`, `TestBlockedReviewRemindsOnlyTheOwner`; `webapp/src/health-banner.test.tsx`: "shows front-of-queue stuck work as its own non-critical line, without health issues", "puts both notices in the header as exclusive badges, or one Notices button on phones", "leaves out a bad restart once an hour passes without another".

### B04 A stack is a queue; the merge gate judges only its front PR

- **Rule:** stacked PRs merge one at a time from the front. The merge gate judges each queue's front PR on its own, not the stack as a whole.
- **Why:** the user merges slices one at a time; judging the whole stack blocked the front PR on work behind it.
- **Origin:** 2aff5903 (11 Dec 2026).
- **Pinned by:** `internal/mergegate/gate_test.go`: `TestMergeGateJudgesOnlyTheFrontPROnItsOwn`, `TestMergeGateHoldsIncompleteReviewAndUnqueued`.

### B05 GUI times are relative

- **Rule:** ordinary timestamps in the website show relative ages ("5m ago", "Requested 3m"), never clock times; the precise time is on hover or in source details. Raw kinds, IDs and timestamps stay out of the banner.
- **Why:** a relative age answers "how long has this been waiting" at a glance, in any time zone.
- **Origin:** 70b0f57c (19 Oct 2026, shared `relativeAge`); banner and issue text b8bb19a6 (6 Dec 2026). Contract: [browser experience](browser-experience.md).
- **Pinned by:** `webapp/src/relative-time.test.tsx`: "distinguishes unknown, future, recent and older dates"; `webapp/src/health-banner.test.tsx`: "shows plain labels and relative times, never raw kinds, IDs or timestamps"; `webapp/src/controller-inbox.test.tsx`: "shows how long ago a message was sent, with the exact time on hover"; `webapp/demo/demo.test.tsx`: "shows how long ago things happened, never a clock time" (queue, Delivery, jobs and job pages of every demo project); `webapp/src/relative-time.test.tsx`: "keeps every other page from writing its own clock times".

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

- **Rule:** when the parser can't read a finished Hosted review, the controller keeps CodeRabbit's raw comments with PR, round, file and line and shows them as "couldn't read" in the tool (`review_hosted_unread_read`, `reviews hosted-unread`) and on the PR page, for the review agent to record by hand. A finding whose layout alone is unknown is imported as its raw text, marked "Layout not recognised", and decided like any other; an unreadable severity is said to be unknown, never guessed. The merge stays held until an agent has compared the review with the import, recorded by hand anything it lacks, and released it. No AI or API key runs in the controller. Each case also becomes a parser fix with a test.
- **Why:** an unread review used to hold its lane with nothing a person or agent could act on.
- **Origin:** b8f35df7 (11 Dec 2026); raw-text findings agreed by the user, 22 Dec 2026, if well checked; the hold kept by the coordinator, 23 Dec 2026.
- **Pinned by:** `internal/reviewexec/hosted_unread_comments_test.go`: `TestReadUnreadHostedShowsTheRawReview`; `internal/reviewruntime/hosted_unread_comments_test.go`; `internal/reviewprovider/hosted_unrecognised_test.go`; `internal/reviewexec/hosted_partly_read_test.go`.

### B09 Every controller fault carries a plain-lookup triage bundle

- **Rule:** a `controller_fault` report shows, on its health issue and in its alert, GitHub's and CodeRabbit's last answers for that PR, deploys in the last 24 hours, the same fault earlier this week, matching log lines and a one-line likely cause. Plain lookups only, no AI.
- **Why:** each fault otherwise started with the same manual digging.
- **Origin:** e2ffc953 (11 Dec 2026).
- **Pinned by:** `internal/instancehealth/instancehealth_test.go`: `TestControllerFaultReachesOperatorsFromAnyProject`.

### B10 Auto-restack is off by default and silent on success

- **Rule:** [Auto-restack](review-source.md#auto-restack) defaults to off, and instance off overrides a project opt-in. A pass already preparing checks the live switch before pushing. Off restores ordinary moved-parent notices and suppresses restack conflict wording. When enabled, every queued PR whose parent moved or merged is restacked, parents first, while it still owes a review or a PR owing a review waits behind it. Stacked PRs whose parent moved or merged get the parent merged into their branch (never rebased: a rebase dropped #163 commits on 12 Dec 2026) and are pushed with a lease (the PR is never merged, never over someone else's commits; PRs under review, with pending fixes or freshly pushed are skipped). A clean restack sends nothing. Only a conflict (or a restack failing for an hour) on a PR whose review is blocked reaches its owner, through that PR's one `review_blocked` notice worded as a conflict, on the B02 schedule. Never a health issue or banner entry.
- **Why:** it is a notice that review is blocked, not stack staleness; a PR that keeps changing must not spam its owner.
- **Origin:** auto-restack commit (12 Dec 2026). The next-in-line-only rule (62bfccee, to spare CI on the runners then shared with FireMUD) stranded #140, #163 and #143 three ways the same day; the user approved replacing it with restack-all on 12 Dec 2026 now that FC has its own runner pool (one CI run per stale slice).
- **Pinned by:** `internal/reviewexec/restack_test.go`: `TestRestackOnlyAConflictBlocksTheOwner`; `internal/reviewworkspace/restack_test.go`.

### B11 A stale review request is replaced or reported, never silently rebound

- **Rule:** a review request stays pinned to its exact head. A queued, undispatched automatic request whose PR head moved is cancelled as soon as the PR's metadata read shows it, and the scheduler asks for the current head. An explicit request is never moved or cancelled for a new head; it ends held `target_changed` at preparation and its requester is told once to ask again.
- **Why:** a request authorizes one comparison (overrides, quota baselines and markers are bound to it); waiting for its turn lost the lane's slot, and stale explicit requests went unnoticed.
- **Origin:** pinning 61e982b4 and e3e52656 (1-2 Nov 2026); retire and notice added 12 Dec 2026.
- **Pinned by:** `internal/reviewexec/moved_head_retire_test.go`: `TestMovedHeadRetiresOnlyQueuedAutomaticRequests`; `internal/instancehealth/instancehealth_test.go`: `TestStaleExplicitRequestTellsItsRequesterOnce`.

### B12 Wakes are on for every worker, with no manager step

- **Rule:** a worker's own Codex wake claim is served to the machine's host wake helper with no manager opt-in, and one manager login on a machine covers every project it manages. A location claimed for a worker by another worker is never served. Worker rename needs the same write access as worker creation.
- **Why:** worker identity under a shared plugin login is honour-based, so a gate that only stops a dishonest worker adds onboarding friction and no safety. Gates stay where an honest mistake does real damage (credentials, paid reviews, project delete, health settings).
- **Origin:** manager opt-in added in 26f35964 (10 Dec 2026); removed 12 Dec 2026.
- **Pinned by:** `internal/jobs/host_wake_test.go`: `TestHostWakeAttention` (self-claim enrolled without host_wake, claim made for another worker excluded); `internal/server/worker_rename_test.go`: `TestWorkerRenamePreservesIdentityAndRequiresProjectWrite`. Gap: the helper following every managed project is proven live with `fc-wake -check`, not by a test.

### B13 Watched branches are picked at project setup, never derived

- **Rule:** the branches whose head CI raises a `branch_ci_failed` health alert are each project's own explicit list, picked at project setup (usually `main` and `develop`) and changed only by a project writer. Nothing is added automatically, for example from the base branches of queued PRs.
- **Why:** FireController is generic: each project decides which of its branches matter, and a derived list would watch branches nobody chose.
- **Origin:** the user, 12 Dec 2026, after FireMUD develop broke unnoticed.
- **Pinned by:** `internal/instancehealth/branch_ci_test.go`: `TestWatchedBranchCIAlertsOperators`.

### B14 Hosted dispatch is serial until CodeRabbit confirms the run, then moves on

- **Rule:** automatic Hosted dispatch starts nothing else until CodeRabbit has visibly started the current review (its check run or progress comment for that review's trigger), so the front PR gets the slot on a one-per-hour plan. Once it is confirmed running, the next PR in queue order may ask whether another review can start. A stated CodeRabbit cooldown on any Hosted request of the project is the project's: it holds every Hosted request, automatic or asked for, until the stated time, even after the request that was told is cancelled or its PR gets a new commit. Meanwhile the first PR in queue order lines up without asking CodeRabbit, so queue order decides who goes first when it ends, and every waiting Hosted card shows the time left. Projects never share an allowance cooldown; a chat cooldown holds every lane on the account, and a request it stopped before the review was posted, automatic or asked for, goes back to its place in the queue and starts by itself afterwards, with no stopped notice. Each time an account meets its chat limit, one critical health alert reaches the operators and the phone and clears by itself when the limit ends, and waiting cards say "Chat limit", not "Rate limit".
- **Why:** paid and trial plans allow more than one review at a time; serial one-at-a-time reviews waste them, while a one-per-hour plan must not spam allowance queries. One PR's answer is valid for all of them.
- **Origin:** the user, 12 Dec 2026; the wait shared by every request and shown on every card, 22 Dec 2026; a review stopped by a chat cooldown goes back to its place in the queue and starts again by itself, asked-for ones included, 23 Dec 2026 ("Yes, it should retry after the chat limit, of course"); the chat limit named on the card and alerted each time, asked for the same day.
- **Pinned by:** `internal/reviewexec/hosted_confirmed_running_test.go`: `TestHostedLaneStaysSerialUntilFrontRunIsConfirmed`, `TestHostedCooldownHoldsTheWholeLane`, `TestHostedChatCooldownHoldsTheLaneThenRetriesTheStoppedFront`, `TestHostedChatCooldownNeverRequeuesAskedOrPostedWork`; `internal/reviewexec/stopped_notifications_test.go`: `TestStoppedNoticeSilentWhileChatCooldownWaits`; `internal/reviewexec/hosted_shared_cooldown_test.go`: `TestHostedCooldownIsSharedAfterItsRequestIsCancelled`, `TestHostedCooldownLinesUpTheNextPRPastAPausedOne`, `TestProgressNamesTheChatLimit`; `internal/instancehealth/chat_limit_test.go`: `TestChatLimitAlertsOncePerHitAndClears`; `internal/reviewexec/hosted_reopen_priority_regression_test.go`: `TestHostedAutomaticReopenedEarlierPRPrecedesRetainedLaterCooldown`; `internal/reviewexec/reservation_scope_test.go`: `TestReservationScopeHostedConfirmedRunReleasesAccount`.

### B15 One request provisions a worker and queues its chat

- **Rule:** a manager can create a worker, set its role, assign a new or existing job and request a Codex or Claude Code chat with one idempotency key. The launch happens on an opted-in host.
- **Why:** handing off work is routine, and a worker, job, role and chat request should not require separate setup calls.
- **Origin:** the user, 12 Dec 2026.
- **Pinned by:** `internal/jobs/worker_spawn_test.go`: `TestWorkerSpawnProvisionClaimAndReplay`, `TestWorkerSpawnExistingJobGuardAndReassignmentBeforeLaunch`.

### B16 Full race runs on the front of each stack, protected PRs and every push

- **Rule:** a same-repository PR whose base is another PR branch (a middle stack PR, ready or draft) runs the light checks (source/browser, packaged qualification, container, Windows smoke) with no race and no macOS, and reports `stack-validate`. Every PR into `main` or `develop`, every fork PR and every `develop` and `main` push run all twelve race shards. All of them run macOS too, except `develop` pushes (the user, 23 Dec 2026). A macOS smoke job GitHub never gave a runner does not fail `validate`; Windows and any Mac that ran must still pass (the user, 23 Dec 2026). The required `validate` check on a main-bound PR requires full race on its merge. A same-repository code PR into `main` races light, reporting `review-validate`, until the FireController review gate says all its reviews are closed; the gate then reruns its CI in full ([review-closed race](../tools/ci/README.md#review-closed-race)). [CI selection](../tools/ci/README.md#go-race-scope) defines eligibility.
- **Why:** each PR is raced in full once it reaches the front, before it can merge, so racing it earlier in the stack repeats the same work; `develop` and `main` pushes still catch anything a light run misses.
- **Origin:** the user approved changed-package race on 12 Dec 2026 and replaced it with no race on middle PRs on 18 Dec 2026, because changed-package race still ran nearly the whole suite. On 19 Dec 2026 the user approved front-full, middle-light for the stack; the deepest-PR full run was dropped because it needed a write-token default-branch workflow that `main` keeps report-only. The user agreed the review-closed full race on 17 Dec 2026 and asked for it to be built on 23 Dec 2026, through the project coordinator: light checks on review-fix pushes, the full race once reviews close, and a PR never mergeable without it.
- **Pinned by:** `tools/ci/test_validate_ci.py` `test_light_mode_is_limited_to_verified_stack_pr_shape`, `test_develop_push_runs_windows_only_and_main_keeps_macos`; `test_macos_without_a_runner_holds_nothing_up`; `tools/ci/test_native_smoke_retry.py` `OnlyMacosLostTest`; `tools/ci/test_scheduling.py` `test_develop_pushes_skip_macos_and_other_full_runs_keep_it`; `tools/ci/test_development_checks.py` exercises the required validation gate.

### B17 A proven-ended CLI attempt releases its PR when its capture cannot be decoded

- **Rule.** FireController releases the PR reservation after durable process-exit proof and a definitive decoder refusal on the original retained bytes. It keeps the raw capture, original accounting and an audit of the settlement. A transient read refusal keeps the hold. The settlement grants zero review credit.
- **Origin.** The user, 12 Dec 2026.
- **Pinned by.** `TestUnreadableCLISettlementRequiresExitAndPreservesCustody` and `TestCLICaptureRecoveryDistinguishesDecoderAndReadRefusals`.

### B18 Oversized PRs hold before a review attempt

- **Rule:** automatic Hosted and CLI selection holds a PR above the project file ceiling as **Too many files** before creating a review attempt. A comparison at or below the ceiling is eligible again under the ordinary checks. The explicit per-request file-limit override is the only bypass. [Review execution](review-execution.md) owns the contract.
- **Why:** operators should see the size hold before automatic review work is spent.
- **Origin:** the user, 12 Dec 2026.
- **Pinned by:** `internal/reviewexec/file_limit_override_test.go` checks both lanes, zero attempts, selection at the cap, a smaller comparison after a push and the explicit override. `webapp/src/next-reviews.test.ts` checks the label while a later PR is up next.

### B19 A person-facing job blocker alerts the job creator

- **Rule:** a newly recorded person or text blocker on actionable work sends one inbox notice to the creator or, if the creator cannot be notified, the project coordinator. The worker who set the blocker is excluded. Dependency-only waits stay quiet. Repeated edits share the owned-condition schedule in B02. Clearing the last person-facing blocker, parking or completing the job withdraws its pending notice.
- **Why:** a worker waiting for a decision can go idle while the person who can unblock it remains unaware.
- **Origin:** the user, 12 Dec 2026.
- **Pinned by:** `internal/instancehealth/job_blocker_test.go`: `TestJobBlockerNotices`.

### B20 Health has its own tab

- **Rule:** the [Health tab](instance-health.md#access) has a tile for FireController, one for its backups and one for each computer its agents run on, coloured by how it is doing. Backup status shows nowhere else, apart from the notice a backup problem raises. It opens on the worst one, and only the picked one shows below, so a problem always sits under what it belongs to. FireController's issues are grouped by what they are about. They default to open, and All issues and Resolved stay in the URL. An issue has a copyable agent handoff. Resolution needs write access and a note.
- **Why:** the operator can inspect and hand off a fault when the coordinating agent is unavailable.
- **Origin:** the user selected options 1A and 2A on 12 Dec 2026. The tiles: the user, 24 Dec 2026, from three options ("Tiles approved"), after saying of an earlier look that "I can't tell who they relate to". Backups: the user, 25 Dec 2026, from before and after pictures, instead of a line at the bottom of every page.
- **Pinned by:** `webapp/src/health-page.test.tsx` checks the tiles, backups among them, visibility in any project, URL filters, details, handoff and writer controls.

### B21 Retiring a worker hands pending messages to the retirer

- **Rule.** Retirement transfers pending incoming messages to the acting worker, or to the project coordinator when the caller has no worker. Unread and seen-but-unacknowledged messages arrive unread and each emits a new incoming event. Acknowledged history stays with the retired worker. Retirement requires project write.
- **Why.** Pending coordination needs a new owner when a worker retires.
- **Origin.** The user selected option B on 12 Dec 2026.
- **Pinned by.** `TestWorkerRetirementForwardsPendingMessagesAndWakesRetirer` and `TestWorkerRetirementForwardsControllerNoticeToProjectCoordinator`.

### B22 Restore proof and offsite batch wait for each other

- **Rule.** The second service waits before allocating scratch and gets its full active-run budget afterward. A running proof or a batch queued behind it leaves deploy free to take its existing locks and prune helper releases.
- **Why.** Restore scratch and offsite staging use the same volume. Their overlap can consume the batch's required headroom before any destination receives a backup.
- **Origin.** 12 Dec 2026 offsite headroom failure.
- **Pinned by.** `test_proof_waits_for_batch_before_allocating_scratch` and `test_batch_waits_for_proof_but_deploy_can_switch_and_prune` in `tools/restore-proof/test_restore_proof.py`.

### B23 Claude.ai routine wakes coalesce per worker

- **Rule.** Routine workers get one automatic wake for a burst, with a live per-worker minimum interval that defaults to 15 minutes. Events arriving during the hold join the next wake. [Worker wakes](worker-wake.md#routine-wake-interval) owns the contract.
- **Why.** Each routine wake can spend a Claude turn.
- **Origin.** The user, 12 Dec 2026.
- **Pinned by.** `TestRoutineWakeCoalescesAndUsesLiveInterval` and `TestRoutineWakeFailureKeepsCursor` in `tools/wake/notifier_test.go`.

### A worker can sleep while a command runs

- **Rule.** A worker that only waits for a long command on its machine can [record that wait and end its turn](job-state.md#sleeping-while-a-command-runs). It is woken when the command ends, however it ends, and at the wait's time limit when nothing is known. The job shows what it waits for and until when. FireController doesn't know the command runner, and the runner gets no login. CI, reviews and other jobs keep their own waits.
- **Origin.** The user, 23 Dec 2026 ("I think that change sounds good"). The time limit and looking commands up through the wake helper were our choices.
- **Pinned by.** `internal/jobs/command_waits_test.go`; `tools/wake/commands_test.go`.

### B24 Review dispatch holds stop new provider work

- **Rule.** The [dispatch settings](settings.md) gate new Hosted allowance queries and review posts and new CLI provider processes, including work already preparing. An instance hold vetoes a project override. Existing Hosted requests and running CLI attempts can settle.
- **Origin.** The user approved the live settings slice on 12 Dec 2026.
- **Pinned by.** `TestDispatchHoldBlocksSelectionReservationAndAdmission`, `TestObserveHostedAllowanceStopsPreparingBeforeNewQuery`, `TestObserveHostedAllowanceRecoversIssuedQueryAfterPreparationCancelled`, and the dispatch-hold cases in `TestHostedDriverFinalGuardsPreventReviewPOST` and `TestCLIDriverFinalGuardsPreventProcessStart`.

### B25 Optional review facts sit below the desktop slots

- **Rule:** the desktop [review fact strip](browser-experience.md#default-delivery-homepage) gives optional content full-width lines below the slots and keeps Diff, CI and Merge aligned across rows.
- **Why:** an observation on one row should leave its PR facts aligned with the rest of the queue.
- **Origin:** 3d76ddd50 (13 Dec 2026).
- **Pinned by:** `webapp/scripts/fact-strip-align.mjs`, run by `make browser-smoke`: measures the built layout in Chromium with and without optional facts.

### B26 Worker chats start in the project's main checkout

- **Rule:** [worker spawn and manual launch](worker-wake.md#spawn-a-worker) open Codex and Claude Code in the host's configured main checkout for that project. The spawned worker creates its own worktree from there when editing the repository.
- **Why:** the Codex app groups chats by their launch directory, and workers still need isolated edits.
- **Origin:** the user, 13 Dec 2026.
- **Pinned by:** `tools/wake/worker_spawn_test.go`: `TestWorkerLaunchHostDelivery`; `internal/jobs/worker_spawn_test.go`: `TestWorkerSpawnProvisionClaimAndReplay`.

### B27 Inbox reminders use the worker's existing wake

- **Rule.** Revisit pending inbox messages after an hour and every four hours thereafter. Coalesce reminder and arrival attention into one wake and build the digest at delivery. The acting worker’s CLI and MCP inbox lists start with the same pending summary line. [Worker wakes](worker-wake.md#wake-rule) owns the wake contract.
- **Pinned by.** `TestInboxReminderCoalescesAndStopsOnAcknowledgment`, `TestWakeDigestUsesCurrentPendingInboxAndGroupsNotices`, `TestRemoteConnectorEvents` and `TestPendingInboxDefaultsFindUnhandledBehindHandledHistory`.

### Reports clear on read and questions stay open until resolved

- **Rule.** A [worker report](local-api.md#durable-messages) leaves the pending inbox when the bound recipient with project write access opens its full message or conversation page, marks it seen, or acknowledges it. A preview, a sender read, or a read-only credential does not clear it. Questions remain pending until the recipient answers in the thread or closes them as obsolete with a reason. Bulk receipt operations skip open questions. The inbox and wake summaries count open questions separately.
- **Origin.** The user, 13 Dec 2026.
- **Pinned by.** `TestMessageKindLifecycle` and `TestMCPMessageKindRoundTrip`.

### B28 Schema changes make a fresh managed backup due at startup

- **Rule.** A schema version mismatch in the newest retained managed bundle advances the [local schedule](backups.md#managed-scheduling-and-retention) to startup. The [offsite batch](offsite-backups.md#coordinated-destinations) reports `waiting_for_backup` when version mismatch prevents it from selecting a new source.
- **Why.** A schema-changing deploy can leave the newest local bundle incompatible until the next scheduled snapshot.
- **Pinned by.** `TestManagedRestartAdvancesDueTimeForRetainedSchemaChange` and `TestBatchSkipsStaleSchemaUntilFreshBackupArrives`.

### Deploy requests a safe stop for running backups

- **Rule.** A deploy that needs [backup custody](backups.md#coordinated-storage-phases) requests cooperative cancellation by default. A stopped backup records `cancelled_by_deploy` and keeps verified copies and its next scheduled run. Only when deploys have starved an offsite destination (last attempt cancelled by deploy and no verified copy in the last 2 hours) does deploy wait for the scheduled batch to try all destinations within its ordinary bounds. Deploy proceeds only after acquiring both custody locks.
- **Origin.** The user, 13 Dec 2026. `89eeb000b` moved custody before bulk receipt and image import. `0c9d023c7` separated the earlier finite custody waits, and `69beb6b4c` removed the deadline from the host deploy queue.
- **Pinned by.** `TestDeployCancelsOffsiteAtSafePoint`, `TestDeployCancelsManagedCreationAndKeepsPreviousSuccess` and `test_deploy_requests_cooperative_cancellation_before_bulk_receipt`.

### B29 The merge gate explains review holds

- **Rule.** The [GitHub merge gate](github-merge-gate.md#what-the-signal-proves) names the front PR and its specific review hold in the published status, including when the final recheck finds the hold.
- **Why.** A generic failure gives the PR owner no way to tell whether the current comparison needs review or existing review work is still pending.
- **Pinned by.** `TestMergeGatePublishesSpecificReviewHold`.

### B30 The merge gate uses retained review lane completion

- **Rule.** A new head or base preserves the [merge gate's review lane completion](github-merge-gate.md#what-the-signal-proves). Required lanes must be finished or explicitly closed, and pending review work still holds the gate.
- **Why.** Updating the comparison does not reopen reviews that the queue already shows as done.
- **Origin.** The user, 13 Dec 2026.
- **Pinned by.** `TestMergeGateUsesLaneCompletionAcrossComparisonChanges`.

### B31 The merge gate checks review lanes and native CI

- **Rule.** The [merge gate](github-merge-gate.md#what-the-signal-proves) evaluates a front PR's review lanes by PR number and its native CI for the verified test merge. When front PRs share a test-merge SHA, a single GitHub status reports their combined result.
- **Why.** The gate follows review progress in the queue and the native CI result for the comparison GitHub may merge.
- **Origin.** The user, 13 Dec 2026.
- **Pinned by.** `TestMergeGatePublishesOneStatusForSharedTestMerge` and `TestMergeGateJudgesOnlyTheFrontPROnItsOwn`.

### Typed job waits and missing work

- **Rule.** Typed blockers clear by identity. The last clear makes actionable work ready and sends one durable inbox notice. Overdue launch receipts and quiet jobs use owned notices and the separate stuck-work display.
- **Origin.** The user, 13 Dec 2026. Job dependencies originated in `c737523da`, creator notices in `3a8fdd6f9`, stuck-work visibility in `a375cfd00` and worker launches in `9a57d1a98`.
- **Pinned by.** `TestJobBlockersBlockAndReleaseOnCompletion`, `TestPullBlockersFollowVerifiedPRFacts` and `TestJobQuietAndLaunchAttention`.

### B32 The coordinator feed covers watched-branch CI and verified queued merges

- **Rule.** The project coordinator receives red and changed watched-branch CI and verified queued merges into watched branches when the [coordinator feed](project-roles.md#coordinator-feed) is enabled. Quiet delivers merges to the inbox without starting or re-arming a wake; a red watched branch still wakes the coordinator. Existing recipients take precedence for the same event.
- **Pinned by.** `TestWatchedBranchCIAlertsOperators`, `TestCoordinatorMergeUsesVerifiedBaseAndPreservesExistingDelivery`, `TestQuietCoordinatorFeedIsReadableWithoutWakeDebtAndDoesNotHideUrgentTraffic`, `TestHostWakeAttention` and `TestRemoteConnectorEvents`.

### Chat lifecycle notices go to the project coordinator

- **Rule.** When a retiring or restoring worker has a wake location outside the host helper's chat archive support, FireController [notifies the active project coordinator](worker-retirement.md#chat-lifecycle-notice) with the exact wake kind and target. A worker never receives this notice about its own transition.
- **Pinned by.** `TestWorkerChatLifecycleNotifiesCoordinator`.

### Retiring a worker archives its local Codex chat

- **Rule.** The [host helper](worker-retirement.md#host-chat-archive) archives the retired worker's local Codex chat with a host-wake claim once active workers no longer claim it. Restoring the worker unarchives the chat if the helper archived it and the wake claim still matches.
- **Origin.** The user, 13 Dec 2026. `34d22adef` introduced guarded retirement. `1a8fd0d19` made wake delivery reopen archived Codex chats.
- **Pinned by.** `TestCodexRetirementAndRestoreAcrossPolls`.

### Pending review results lead the lane status box

- **Rule.** When a [review lane](browser-experience.md) has a pending execution count and no current status, adjudication or fixes label, the first line shows the awaiting-result count and the second line shows the round allowance and its details. A review that has not started yet reads "1 queued" instead of "1 awaiting review result".
- **Origin.** The user, 13 Dec 2026; "queued" until it starts, the user, 24 Dec 2026.
- **Pinned by.** `webapp/src/review-progress.test.tsx` checks the queued wording. `webapp/src/review-three-line-pill.test.tsx` checks a verified Hosted request after it starts running.

### B33 Derived-data backfills run online after startup

- **Rule:** a schema step adds schema and a pending marker only. Filling derived data for existing rows runs after the daemon serves, in short resumable batches that share the writer with live traffic, and readers fall back to the source rows for keys not yet covered. Startup refuses a pending backfill the binary does not know.
- **Separate comparison-schema contract:** installing or repairing the comparison ledger runs its backfill in one exclusive startup transaction under the [per-domain migration budget](hosting.md#startup-schema-migrations). A failed retry starts the domain from the beginning; it cannot resume a partial result. See [the comparison ledger contract](reviews.md).
- **Why:** a migration that walked all review history took ~9 minutes on 4 Dec 2026, overran the pod's 30 s per-domain startup deadline and caused an outage that rollback could not fix.
- **Origin:** this change (19 Dec 2026), job_771d4e59.
- **Pinned by:** `internal/core/backfill_test.go`: `TestBackfillLargeHistoryRunsOnlineAndReadsStayCorrect`, `TestBackfillResumesFromCursorAfterRestart`, `TestCheckBackfillsFailsClosedOnUnknownMarkers`; `cmd/fcd/migrate_test.go`: `TestMigrateRefusesUnknownPendingBackfill`.

### B34 Lock-capable deploys hand over without a gap

- **Rule:** when both images support the daemon lock, a deploy starts the new instance beside the old one. The new fcd holds requests, runs its read-only startup checks and reports ready, then waits for the daemon lock. The old fcd releases the lock when it exits, after a 1 s `preStop` while the ingress drops it. Requests reaching the successor are held for up to 30 s. If still waiting, they receive a retryable 503 with `Retry-After: 1`. Only one daemon ever has the database open ([zero-gap handover](hosting.md#zero-gap-handover)). A rollout whose target or running image lacks the lock uses `Recreate`, which stops the old instance before starting its replacement and can temporarily refuse requests. A schema change whose rehearsed migration exceeds 5 s is refused unless the operator accepts the pause.
- **Why:** the 19 Dec 2026 deploy of 8da92daf had a 13 s gap of 502 and 503 responses while the old pod stopped and the new one started.
- **Origin:** the user, 19 Dec 2026, job_e64bf13a.
- **Pinned by:** `cmd/fcd/handover_test.go`: `TestSuccessorWaitsForDaemonLockAndServesHeldRequests`, `TestHandoverGateReportsReadyOnlyAfterPreflightAndHoldsRequests`; `tools/deploy/test_kubernetes.py`: `test_first_lock_image_rolls_by_recreate_then_enables_handover`, `test_handover_strategy_rolls_beside_the_old_pod_without_patching`, `test_rollback_to_an_image_without_the_lock_stops_the_old_pod_first`, `test_running_image_without_the_lock_is_never_run_beside`; `tools/deploy/test_deploy.py`: `test_slow_schema_change_refuses_before_helpers_or_rollout`; `cmd/fcd/handover_test.go`: `TestSchemaChangeValidatesSourceAfterServing`.

### B35 Routing a finding out of a PR releases that PR's merge gate

- **Rule:** the [merge gate](github-merge-gate.md#what-the-signal-proves) holds a PR on open work routed to it, not on work routed out of it. An unassigned route, the default when no fixing PR is obvious, stays visible as backlog and in readiness's `unassigned_routes_pending` warning but does not hold its source PR, the same as a route assigned to another PR.
- **Why:** routing exists so a finding can leave its source PR. On 19 Dec 2026 #203 was held by its own 90 unassigned routes while assigning them anywhere would have released it.
- **Origin:** the user, 19 Dec 2026 ("route if still needs fixing; unassigned is normal/default").
- **Pinned by:** `TestMergeGateUsesLaneCompletionAcrossComparisonChanges` (outbound unassigned and assigned routes pass; the receiving PR is held).

### B36 The next run settles interrupted recovery work

- **Rule:** a deploy, managed backup, retention pass or restore test first [settles what an interrupted run left](hosting.md#interrupted-backup-restore-test-and-deploy-work), from its record and the state it observes. An interruption alone never leaves a permanent hold or needs a flag asserting the outcome. Files it cannot identify are kept.
- **Why:** each interruption had its own partial fix. A failed registration stopped local backups for good, and a failed rollout paused offsite backups until someone reran the staged helper by hand.
- **Origin:** the user, 21 Dec 2026, job_ec945792.
- **Pinned by:** `internal/backup/managed_registration_test.go`: `TestManagedUnregisteredBundleIsRegisteredByTheNextAttempt`, `TestManagedInterruptedStagingIsDiscardedByTheNextAttempt`; `internal/backup/managed_retention_cancel_test.go`: `TestManagedRetentionInterruptedRemovalIsFinishedNextPass`; `tools/deploy/test_pending_recovery_handoff.py`; `tools/restore-proof/test_restore_proof.py`.

### B37 PRs queued by their author wait for nobody until reviews open

- **Rule:** a PR that [author-based queueing](review-execution.md#queueing-prs-by-author) added, while every lane its rule closed is still closed, is not next to review, not an owner work wait and not a stuck line. It counts as waiting work again once its lanes open.
- **Why:** dependency-bot PRs sit on the queue only for the merge gate; reporting them as waiting or stuck would bury real work.
- **Origin:** the user, 22 Dec 2026 (dependency-bot PRs on the queue).
- **Pinned by:** `internal/reviewexec/auto_enroll_test.go`: `TestAutoEnrollAddsChecksAndReviewsForeignCommits` (`AutoEnrolledUnreviewed` before and after reviews open).

### B39 Alerts reach someone who can act, once

- **Rule:** the [alert rules](alerts.md#rules-for-a-new-alert) decide who is told. When a problem needs both an operator and a PR's owner, both are told what to do. While FireController is still retrying a stopped review by itself nobody is told, and one alert follows when the retries run out or do not run. An alert never disappears because its role is empty: the coordinator hears, then operations. So the last operator cannot retire, a retired coordinator's empty roles go to operations, an operator or hosted chat that cannot be woken raises an alert (at once on the phone for an operator), an overload reaches the phone after an hour, a quiet job goes to its assignee before its creator, and a review request dropped by a new head sends one message.
- **Why:** one failing review sent seven unread notices before its real alert, while several real faults reached nobody or only the chat that could not be woken.
- **Origin:** the user, 22 Dec 2026, job_642ea685.
- **Pinned by:** `internal/reviewexec/scheduling_cli_source_retry_test.go`: `TestAutomaticFaultStopRetriesUntilScheduleEnds`; `internal/reviewexec/stopped_notifications_test.go`: `TestStoppedNoticeQuietReasonsAndPreferences`; `internal/instancehealth`: `TestFaultStopAlertsOnlyForRealFaults`, `TestStaleExplicitRequestTellsItsRequesterOnce`, `TestInstanceHealthLifecycle`, `TestCPUWarningNeedsSustainedSaturation`, `TestOverloadRefusalsNeedTwoBusyChecks`, `TestJobQuietAndLaunchAttention`; `internal/inbox/roles_test.go`: `TestRolesRouteMessagesAndSurviveRetirement`; `internal/mcpadapter/remote_events_test.go`: `TestRemoteConnectorEvents`.

### B40 Senders hear when a worker is asleep

- **Rule:** giving a job or message to a paused worker is accepted, never refused. The receipt says the worker is paused and why, and suggests another worker for a job. A worker that nothing can wake gets a similar notice. A person who asks a question from a page is told the same about the project's coordinator. Only clients that ask for the notice get it, because older ones would take the unknown field for a failed send and send again. When an active job stops moving on a paused worker, the project's coordinator is told instead of that worker.
- **Why:** a job given to a paused worker sat untouched because nothing told the sender.
- **Origin:** the user, 22 Dec 2026.
- **Pinned by:** `internal/jobs/worker_pause_test.go`: `TestJobReceiptTellsSenderAboutUnreachableWorker`; `internal/inbox/roles_test.go`: `TestRolesRouteMessagesAndSurviveRetirement`; `internal/instancehealth/job_attention_test.go`: `TestQuietJobOnPausedWorkerReachesCoordinator`.

### B41 Queue order decides the next review slot

- **Rule:** the queue works out one order, Priority included, and the scheduler takes the first ready PR from it, rechecked until the review starts. A PR ahead that has not filed a request yet is checked first and does not lose its turn; requests someone asked for follow the same order. A review that has started is never stopped or repeated; it has started once its request may have been sent to CodeRabbit. One that a restart stopped before that goes back to its place and is sent afterwards. A Hosted request whose comment is still missing from the PR more than ten minutes later counts as never sent, so the same PR asks again. Exception: a free slot waits at most two minutes for PRs that nobody has checked, then the first ready request goes ahead. The selection decision history then names the PRs it started before.
- **Why:** a PR moved to the front was overtaken because a later PR had asked earlier.
- **Origin:** the user, 22 Dec 2026, who also accepted the two-minute exception, and on 24 Dec 2026 that a review stopped before it was sent is sent afterwards, and that a lost request is retried for the same PR.
- **Pinned by:** `internal/reviewexec/review_turn_test.go`: `TestReviewTurnChecksUnrequestedPRAheadFirst`, `TestReviewTurnOrderChangeDuringPreparation`, `TestReviewTurnLeavesStartedReviewAlone`, `TestReviewTurnStuckCheckGivesUpVisibly`, `TestReviewTurnLimitKeepsReadyRequestsInOrder`, `TestReviewTurnLimitKeptWhenCandidateChanges`, `TestReviewTurnRepeatedMovesBackOff`, `TestReviewTurnRejectsStaleDraftVerdict`, `TestReviewTurnRechecksLocalState`, `TestReviewTurnOvertakenWalkIsRetriedWithoutRequest`, `TestReviewTurnOldCachedReadDoesNotDecide`, `TestReviewTurnOvertakenRetryIsWalkedAgain`, `TestReviewTurnLiftedLocalHoldIsWalkedWithoutRequest`; `internal/reviewexec/launch_marker_test.go`: `TestStopAroundLaunchSendsAtMostOnce`, `TestPossiblySentReviewIsNeverQueuedAgain`; `internal/reviewruntime/hosted_lost_request_test.go`: `TestLostHostedRequestIsReleasedAfterTwoReadings`; `internal/reviewexec/walk_ending_test.go`: `TestEveryWalkEndingAfterRestartLeadsToAnotherWalk`, `TestEveryWalkEndingAfterSourceFetchTimeoutLeadsToAnotherWalk`, `TestEveryOtherWalkEndingLeadsToAnotherWalk`.

### B42 Agents log mistakes in one line and the coordinator reviews them

- **Rule.** An agent logs a mistake, surprise, confusion or annoyance as one note with phase `friction` and carries on. FireController itself reminds the project coordinator to review the open entries, weekly by default and configurable, with an inbox message that wakes nobody. See the [mistakes log](notes.md#mistakes-log).
- **Origin.** The user, 22 Dec 2026, as a four-week trial that ends if nothing useful comes in.
- **Pinned by.** `TestFrictionReviewReminder`.

### B43 Pausing asks a working chat to finish up

- **Rule:** when a worker is paused, a chat that is working gets one message saying FireController is asking it to pause: finish up and stop. The message is the same for every provider and nothing is stopped by force. A sleeping chat is not woken for it. Later messages wait, and wake the worker after it is resumed ([details](worker-pause.md#what-the-paused-worker-is-told)).
- **Why:** pausing only stopped new wake-ups, so a chat in the middle of a task carried on and used credits without knowing.
- **Origin:** the user, 23 Dec 2026.
- **Pinned by:** `tools/wake/pause_message_test.go`: `TestAskToPauseTellsAWorkingChatOnce`, `TestDeliverIfWorkingNeverStartsAChat`; `internal/jobs/host_wake_test.go`: `TestPauseAndResumeReachTheWakeFeed`.

### B44 Every row of the desktop review queue starts with a status

- **Rule:** in a window at least 1200 CSS pixels wide, each strip in the [review queue](next-reviews.md) starts with a status of one width: **Review queue** on an ordinary open PR, or what replaces it, such as **Review closed** or **Merged** with its age. Narrower windows and phones leave the ordinary one out.
- **Why:** the words repeat what the lanes say, but the strips line up down the page.
- **Origin:** the user, 25 Dec 2026.
- **Pinned by:** `webapp/scripts/fact-strip-align.mjs`, run by `make browser-smoke`: measures the first segment, Diff, CI and Merge after every status; `webapp/src/review-queue-presentation.test.tsx`.

### Back from PR review history resumes the queue's reading position

- **Rule.** A fresh load, reload or explicit link follows the [review queue fragment](browser-experience.md#refresh-and-reading-position). Back and Forward keep the position saved for that history entry.
- **Origin.** The user, 13 Dec 2026.
- **Pinned by.** `TestPackagedBrowserSmoke`, at `review-history-back-scroll` and `reload-head-position`.

### The queue merge control follows GitHub state, and auto-merge can be set early

- **Rule.** A project writer can merge a clean queued PR after its [review closes](review-workspace.md), and can turn GitHub auto-merge on or off at any time. Turning it on while reviews are open never merges the PR, and works only where GitHub requires the merge gate on its base branch; elsewhere the button stays off and says why on hover. When only the review check holds the PR, the merge label says "After reviews" instead of "Blocked". Buttons in the queue's Scheduling block, menu and popups capitalise each word ("Pause Reviews", "Auto-Merge On"), and "Auto-Merge" is written that way in the merge label too. While the count of incoming findings can't be read, FireController won't merge or turn auto-merge on. The control applies to every base branch. A merged row retains its merged badge and timestamp, when known, without a redundant disabled merge control. A known GitHub refusal greys out the matching action and explains why on hover. Unknown credential access leaves the control available. A draft can't turn auto-merge on, in the browser or through the API. GitHub turns auto-merge off when a PR becomes a draft, and nothing turns it back on.
- **Origin.** The user, 13 Dec 2026; drafts 22 Dec 2026; turning off at any time and unreadable counts 23 Dec 2026; turning it on early and the "After reviews" label 24 Dec 2026; the capitals 24 Dec 2026 ("I prefer upcase such as Reviews and -Merge On").
- **Pinned by.** `TestPullMergeRouteRequiresWriteAndClosedReviews`, `TestPullMergeTurnsAutoMergeOffWhileReviewsAreOpen`, `TestPullMergeTurnsAutoMergeOnWhileReviewsAreOpen`, `TestCIReviewCheckHoldsOnlyWhenEveryOtherRequiredCheckPassed`, `TestPullMergeReviewClosedNeedsReadableIncomingCount`, `TestPullMergePersistsSourceAndFallsBackOnlyWhenClean`, `TestMetadataPairReportsOnlyKnownMergeActionRefusals` and `webapp/src/review-scheduling.test.tsx`.

### A Merge press waits out the merge gate's recheck

- **Rule.** When Merge is pressed while the merge gate is being redone, such as just after another PR merged, FireController [waits and then merges by itself](review-workspace.md#a-merge-press-waits-out-a-recheck). It drops the merge and says why if the PR's head or target branch changes, a check fails or reviews reopen, and gives up after 30 minutes. Several presses in a row all go through, in order, and none merges on a check from before another FireController merge. The row says "Rechecking" instead of "Ready" meanwhile, shows that a merge is waiting, and lets anyone who can merge cancel it. A refused merge gives the real reason.
- **Why.** Pressing Merge on the next PR right after the first was refused with "The PR changed", although nothing in it had.
- **Origin.** The user, 26 Dec 2026, after FireMUD #3643. The user agreed that Merge waits out the recheck and then merges by itself, if the PR's own code hasn't changed and its checks still pass. The 30 minute limit was our choice.
- **Pinned by.** `internal/reviewexec/merge_wait_test.go`, `TestMergeGateReportsWhatEachPassDecidedAndWithdrew`, `webapp/src/review-scheduling.test.tsx` and `webapp/src/review-queue-presentation.test.tsx`.

### A running Hosted review survives source movement

- **Rule.** A confirmed running review stays visible on its original head through parent movement, head movement and restart. After local abandonment it is shown as Abandoned, distinct from a pending review or a verified provider stop. A readable result or proven provider stop replaces its pill. If a later CodeRabbit check on the same PR succeeds and its review is imported, the still-running older check is shown as No result and releases its lane. A later result can still replace the ended pill and earn its original round. A running check with a late result keeps its lane. After an hour without a result it alerts operations and the project coordinator (27 Dec 2026, FireMUD #3652). A validated late result earns its granted round and contributes to taper even after restacking, with one credit for an original request and its replacement.
- **Origin.** The user, 13 Dec 2026, after FireController PR #174. In FireController #174, check 150976203550 stayed in progress on `9bc05bb` after check 150999706536 succeeded on `b770ece` and review 6318905701 was imported. On FireController #173, checks 150944546255 and 150968086711 demonstrate the same-head sequence on `53f61712`. FireMUD #3544 check 150280129862 explicitly concluded `cancelled`, which proves that the original provider check stopped.
- **Pinned by.** `TestStuckHostedActiveAlertsAfterAnHour`, `TestRunningHostedCheckAlertsItsCoordinatorOnce`, `TestRecoverHostedUnpublishedTriggerSupersededByNewHead`, `TestExternalHostedAbandonedLateOriginalHeadPreservedOnce`, `TestHostedOldRunningCheckEndsAfterNewerImportedReview`, `TestHostedNewerExternalPublicationReleasesActiveReservationAndKeepsLateCredit` and the abandoned Hosted attempt case in `webapp/src/review-three-line-pill.test.tsx`.

### The CI pill uses one required-check window

- **Rule.** The [CI pill](review-ci.md#queue-timing) shows queued time from the observed push and running time from the first required job start. Its estimate uses successful windows from the same required set and gate branch. Thin history omits the estimate. Missing timing evidence leaves the pending label available. The pill retains the branch and fits the existing phone cell.
- **Origin.** The user, 13 Dec 2026.
- **Pinned by.** `TestRequiredCITimingUsesSelectedRequiredJobs`, `TestCITimingUsesRecentDistinctMatchingSamplesAcrossRestart` and the elapsed-time cases in `webapp/src/review-queue-presentation.test.tsx`.

### Delivery and Review queue have separate tabs

- **Rule.** [Delivery](browser-experience.md#default-delivery-homepage) shows worker and job lanes. Review queue opens the standalone queue. Both use the shared project shell, merge-head hero and notices. Existing queue fragments on Delivery redirect to the matching queue position.
- **Origin.** The user, 14 Dec 2026.
- **Pinned by.** `TestPackagedBrowserSmoke` checks navigation and absence of worker lanes on queue reload. The review archive browser fixture checks legacy fragments.

### Routed findings reach the receiving PR's worker

- **Rule.** A finding routed to a PR sends that PR's review worker an inbox message when it is routed and again when it is accepted without a fix, even when that PR's own review lanes are closed and even when the worker made the change itself. See [PR inbox notifications](review-notifications.md#following-and-delivery).
- **Origin.** The user, 18 Dec 2026 (PR #206 showed an incoming finding after its Hosted rounds were used up, and nothing told its fixer).
- **Pinned by.** `TestIncomingRouteNotifiesReceivingPRWorker`.

### Queue rows keep their height on phones

- **Rule.** After a new commit, each lane keeps the previous head's progress box, dimmed, until the new head's progress arrives. On phones the CI pill drops "Required" and the branch (the hover detail keeps both), and each lane shows only its latest 3 review tiles; the run count and Review history cover the rest. Scroll anchoring stays on.
- **Origin.** The user, 18 Dec 2026 (PR rows jumped on mobile when lane boxes, CI wording and a fourth tile came and went).
- **Pinned by.** `review-progress.test.tsx` (stale box) and the queue strip test in `review-queue-presentation.test.tsx` (CI wording markup). The 3-tile cut is CSS in `review-queue.css`, checked at 390 px with the row-shift fixture replay.

### A queue row and its side panel are one colour

- **Rule.** On a computer, the panel to the left of a queue row has the same background as the row, whatever state the PR is in: open, draft, priority, merged or closed. The state shows in the row's label and rail, not in the panel.
- **Origin.** Ben, 26 Dec 2026 (a closed row was grey with a reddish panel beside it).
- **Pinned by.** `webapp/src/css-source.test.ts`: "gives the queue side panel the background of the row it joins, in every state".

### Sign in opens over the page

- **Rule.** The header's Sign in button opens the sign-in form in the popup the Scheduling editors use, wherever the page is scrolled to, with the cursor in the field. The page behind it stays where it is, Escape or a tap outside closes it, and signing in stays on the same page. A page that needs a sign-in still shows the form in place.
- **Origin.** Ben, 26 Dec 2026 (the form opened at the top of the page, out of sight for anyone further down).
- **Pinned by.** `webapp/src/shared-project.test.tsx`: "opens sign-in over the page at the same friendly address". Placement and focus are checked in a browser.

### Edit popups open as a centered dialog

- **Rule.** Every Scheduling edit popup on a PR row and the queue's Scheduling menu (Pause Reviews, Close, Hosted, CLI, Scheduling) opens as one square-cornered centered dialog over a lightly dimmed page, the same wherever its button sits, on desktop and phones. A PR's dialogs open with a header naming the PR the way its row heading does. The page behind it is locked and does not move. On phones the dialog takes the full width so it fits without an inner scrollbar. Tapping the dimmed page or pressing Escape closes it. In the rounds popup, Save sits right beside the number it saves, whatever state the PR is in, and closing reviews is a quiet link at the foot; nothing saves by itself, because a review can start seconds after the limit goes up. In the others the main button is at the bottom right, and any second button at the bottom left (Ben, 26 Dec 2026).
- **Origin.** The user, 18 Dec 2026 (on phones the anchored popups were cut off or needed inner scrolling depending on where the row sat, and the page could shift).
- **Pinned by.** The dialog markup check in `review-scheduling.test.tsx`. Placement and the scroll lock are CSS and checked at 390x844 and 1440x900 with the queue fixture, buttons near the top and the bottom.

### Pictures and agents' pages open in the same popup

- **Rule.** A picture or page on a job or question opens in the popup the Scheduling editors use, never over the whole screen: the dimmed page stays visible on every side. It closes with its Close button, Escape or a tap on the dimmed page. A picture opens as large as fits, and a tap on it or on the zoom button enlarges it for small text.
- **Origin.** The user, 25 Dec 2026 (a full-screen viewer looked like being taken somewhere else).
- **Pinned by.** The markup check in `job-questions.test.tsx` and the real-browser check `TestPackagedJobFilesBrowser`, at phone and computer size.

### Single PRs sit above every stack without Priority

- **Rule.** In Auto, a proven single PR (based on the delivery branch, with no children) always sorts above every stack that has no Priority, including a stack that can't be placed (for example its parent was closed). A Priority flag still moves its stack above ordinary singles. Stacks that can't be placed keep their place relative to the other ordinary stacks.
- **Origin.** The user, 20 Dec 2026 (new single PRs #3586 and #3587 sat below a stack frozen by its closed parent).
- **Pinned by.** `internal/reviews/queue_topology_components_test.go`: `TestTopologySinglesLeadEveryStackWithoutPriority`.

### Spawning a worker always names its model and effort

- **Rule.** Every request that starts a new worker chat names the model and the effort, for Codex and Claude Code alike: the API, MCP `worker_spawn`, `workers spawn` and the wake helper's manual launch. A request without either is refused with a message asking for it. There is no default, and both go to the runtime as given; `not_applicable` is the explicit effort for a model without effort levels. When Codex opens the chat with other settings, no task is sent and the launch fails.
- **Origin.** The user, 22 Dec 2026 (a worker meant for a cheap model opened on the host's more expensive default).
- **Pinned by.** `internal/jobs/worker_spawn_test.go`: `TestWorkerSpawnProvisionClaimAndReplay`, `TestWorkerLaunchReportsStartedSettings`; `internal/mcpadapter/multiproject_remote_http_test.go`: `TestRemoteWorkerSpawnAdvertisedFields`; `internal/cli/project_owner_test.go`: `TestProjectOwnerCLIExistingOperationsAndPrivateCredentialHash`; `tools/wake/verified_launch_test.go`: `TestLaunchRefusesMissingSettings`, `TestCodexLaunchStopsOnOtherSettings`.

### A wrong wake address doesn't cut a worker off

- **Rule.** When a worker claims a chat that does not exist on its machine, its wakes keep going to the last chat that worked and its coordinator is told once. Wakes that keep failing for 10 minutes raise one health issue, whichever login follows the worker, and the next wake that gets through clears it. [Worker wakes](worker-wake.md#wake-rule) owns the details.
- **Origin.** The user, 23 Dec 2026 (a worker mistyped its chat ID while claiming again and went quiet with no alert).
- **Pinned by.** `tools/wake/last_chat_test.go`; `internal/jobs/wake_location_missing_test.go`: `TestMissingWakeChatTellsTheCoordinatorOncePerClaim`; `internal/cli/project_lifecycle_host_wake_test.go`: `TestWakeClaimReadsTheChatItRunsIn`.

### Findings have three severities

- **Rule.** Major, Minor and Trivial are the only severities, the same everywhere: counts, lists, search, agent reads and scores. A finding CodeRabbit calls Critical is Major, including findings stored before this rule; their stored record is not rewritten. A finding whose severity can't be read is shown as unknown.
- **Origin.** The user, 23 Dec 2026 ("the apps, as far as I'm concerned, only supports 3 types").
- **Pinned by.** `internal/reviews/timeline_test.go`; `internal/reviewexec/adjudication_severity_test.go`; `internal/reviewprovider/hosted_findings_test.go`.

### Review rounds are scored major 5, minor 2, trivial 1

- **Rule.** A round's score adds 5 points for each accepted major, 2 for each minor and 1 for each trivial. It is for reading trends only. [The review graphs](browser-experience.md) show each round as a bar split by severity. Hosted and CLI never share a graph or a scale.
- **Origin.** The user, 23 Dec 2026 (3/2/1 made nine minors outscore three majors). The bars and the separate graphs: the user, 24 Dec 2026 ("one can taper to 0 while the other one's still got heaps of findings, so they cannot be mixed").
- **Pinned by.** `webapp/src/review-score-graphs.test.tsx`: `weights accepted findings, numbers loaded rounds from the total and smooths over three rounds`, `stacks a bar by severity, keeps a scale for each channel and shows a zero and an unknown round`.

### "Levelled off" is advice only

- **Rule.** A PR's page says "Levelled off", with the reason beside it, on the Hosted or CLI graph whose last 3 rounds found no major and averaged 5 points or less, with no change of 1,000 lines or more between them. Each channel is judged by itself, never together. Otherwise nothing shows. It never adds, skips or stops a round. [Browser experience](browser-experience.md) owns the details.
- **Origin.** The user, 23 Dec 2026. Each channel by itself: the user agreed on 24 Dec 2026.
- **Pinned by.** `internal/reviews/levelled_off_test.go`: `TestLevelledOffRule`.

### Findings are listed by severity, then decision

- **Rule.** An expanded review on a PR's page, and the single review page, list findings Major, Minor, Trivial, then unknown severity. Within each severity, routed come first, then accepted, then rejected. See [PR history inspection](browser-experience.md#pr-history-inspection).
- **Origin.** The user, 22 Dec 2026; three severities, 23 Dec 2026. Undecided first and deferred before rejected were our additions, not the user's choice.
- **Pinned by.** `webapp/src/review-history.test.tsx`: `lists findings by severity, then decision, and keeps each link on its own finding`.

### Every person and every agent has their own inbox

- **Rule.** A person's [inbox](job-questions.md#people-and-their-inboxes) is there when they sign in, with nothing to claim or set up. Their profile is made the first time they do something in their own name, so a login that agents use to look at pages never becomes a person. The inbox asks once what to call them, and a login's label is never their name. A person can always change their own name and answer their own questions, whatever worker is selected and without permission to manage the project. A question goes to the person the agent names, otherwise to whoever asked for the job, otherwise to everyone on the project. The first person to answer keeps it. It is never handed to somebody else by itself when its person loses access, not even a new one about work they asked for: the agent is told each time.
- **Origin.** The user, 23 Dec 2026 ("inboxes are attached to an entity. They could be a human user or agent worker"; approved the plan the same day). It replaces one named person per project, who had to press "Send questions to me". Everyone getting a question when nobody is named, and two logins being two people, were our choices, shown in the approved plan. The user, 24 Dec 2026: the name rules, and that agents' logins are not people. Making the profile at the first action instead of at sign-in was our choice.
- **Pinned by.** `internal/jobs/people_test.go`; `cmd/fcd/migrate_test.go` for profiles made before; `webapp/src/job-questions.test.tsx`: `shows the name agents see, with nothing to set up first`, `asks once what to call someone, and never shows the name they started with`; `webapp/src/job-questions-api.test.ts`.

### A message from a job page goes to the agent that has the job

- **Rule.** [Message the agent](page-questions.md) on a job page goes to whoever has the job, wakes them, and says beforehand who gets it and who can see it. An unanswered message moves with the job, and waits when nobody has it. The reply shows on the job page and as unread in the sender's inbox until they mark it as read or write back. A conversation belongs to the person who started it. A PR page still goes to the coordinator.
- **Origin.** The user, 23 Dec 2026 (approved the plan). Sending a message about a finished job without an agent to the coordinator, and the "Mark as read" button, were our choices.
- **Pinned by.** `internal/jobs/page_message_test.go`; `webapp/src/page-questions.test.tsx`; `webapp/src/job-questions.test.tsx`: `lists a new reply under its job, with a way to answer and a way to clear it`.

### Every part of an inbox card is its own zone

- **Rule.** A card in a person's inbox, and a question on a job page, has a coloured band saying what it holds up, then the job, the question in large type, the messages with the person's own on a tint, and the answer on a tint of its own. The band's colour differs for the whole job, one step, waiting for the agent, a new reply, an agent that couldn't be reached, and settled.
- **Origin.** The user, 23 Dec 2026 (wanted the parts more distinct, and picked "Zones" from three looks).
- **Pinned by.** Nothing can test the look. It is CSS in `webapp/src/job-questions.css`, checked in the demo at 390px and 1280px.

### A person's inbox starts with their questions

- **Rule.** The project banner with the review queue is folded into one bar on a person's own inbox, so the first question shows without scrolling. A tap opens it. Every other page keeps it open.
- **Origin.** The user, 24 Dec 2026.
- **Pinned by.** `webapp/src/project-views.test.tsx`: `folds the banner only on the person's own inbox, one tap from open`.

### An answer is confirmed where the question was

- **Rule.** After an answer, a confirmation takes the question's place, with the question, the answer and who got it, until the user leaves the page. The page doesn't jump. A tapped notification puts its question at the top of the screen, just below the page's header, also when it has been answered since. See [where it shows](job-questions.md#where-it-shows).
- **Origin.** The user, 24 Dec 2026 (the old "Sent to" line was barely noticeable).
- **Pinned by.** `webapp/src/job-questions.test.tsx`: `confirms an answer where the question was, until the agent asks again`; `internal/jobs/question_push_test.go` for the address a notification opens. Where the page scrolls is checked in the demo with a browser.

### Every worker has a page, and switching is quick

- **Rule.** Every worker has [a page](browser-guide.md#a-workers-page) with its inbox, jobs and details, and every worker's name on the website opens it. The Inbox tab is only the person's own. From one worker's inbox another is one or two taps away, without going back. The page shows what FireController knows, such as the jobs' last movement, and never asks workers to report a status.
- **Origin.** The user, 24 Dec 2026 ("if I had to go to each worker's inbox via clicking on their worker first, that'll be very annoying"). The order of the list, folding the notices and messaging a worker as yourself were our choices.
- **Pinned by.** `webapp/src/worker-page.test.tsx`; `internal/inbox/worker_inboxes_test.go`: `TestWorkerPageMessagesAndInboxOrder`.

### People only read a worker's inbox

- **Rule.** On the website, a worker's inbox shows whether each message is unread, seen or acknowledged, with no button to change that. Only the worker clears its messages, through its own tools, so nobody makes it miss one.
- **Origin.** The user, 24 Dec 2026 (approved removing "Mark seen" and "Acknowledge").
- **Pinned by.** `webapp/src/worker-page.test.tsx`: `shows questions, then messages, then what was handled, and nothing that clears them`.

### An agent's login works only as that agent

- **Rule.** A new login that can read and write names the one worker it acts as. Acting as every worker has to be asked for (`any_worker`). Giving a read-only login write needs the same choice, and so does adding a login that names no worker to another project with write. Logins for people (read-only or manage), shared plugin sign-ins and logins that already exist are unchanged.
- **Origin.** The user, 23 Dec 2026, after a setup trial where one agent could send messages as another.
- **Pinned by.** `internal/server/login_worker_test.go`: `TestReadWriteLoginNeedsItsWorkerNamed`, `TestGivingAReaderWriteNeedsItsWorkerNamed`, `TestAddingALoginWithWriteNeedsEveryWorkerSaid`.

### Agents' questions go to the user's own inbox

- **Rule.** People are users and agents are workers, kept apart. An agent asks the user a [question on a job](job-questions.md), holding one named step or the whole job, and carries on with the rest. The website's inbox opens on the user's own questions, not on a worker. Only the signed-in user can answer. Picking an option settles the question; a typed answer waits for the agent to accept it, ask again or withdraw. The answer wakes the job's assignee once, and is kept for the next assignee when there is none.
- **Origin.** The user, 23 Dec 2026.
- **Pinned by.** `internal/jobs/questions_test.go`; `webapp/src/job-questions.test.tsx` (the inbox, the number on its tab and who can answer).

### The phone only gets alerts FireController knows about

- **Rule.** FireController sends every health alert to the operators' phone itself, records it, and [shows it](instance-health.md#phone-alerts) on the Health page and to agents. The one exception is the outside monitor's "site down", because FireController can't report that. The [signal that it is alive](instance-health.md#heartbeats) comes from the controller, after a full round of its own checks, and no other script alerts the phone.
- **Origin.** The user, 24 Dec 2026 (about ten alerts a day, most of them false, from a separate backup check that no agent could see). Asked for fewer separate pieces.
- **Pinned by.** `internal/instancehealth/phone_alerts_test.go`; `internal/instancehealth/instancehealth_test.go`: `TestBackupKeyCopyFailureOrSilenceOpensAnIssue`; `tools/recovery/test_backup_key.py`.

### The backup key is stored beside the backups

- **Rule.** Offsite backups stay encrypted, and [their key and a restore note](offsite-backups.md#the-key-beside-the-backups) are kept beside them in every cloud, so one cloud account is enough to restore. The server's set-up files without secrets are kept there too. Its other secrets are not.
- **Origin.** The user, 23 Dec 2026 (never asked for encryption that could lock the backups, and preferred this to a mix of plain and encrypted copies).
- **Pinned by.** `tools/recovery/test_backup_key.py`.

### A new question or reply can reach the user's phone

- **Rule.** A user can turn on [notifications on a phone](job-questions.md#on-a-phone). The choices are a notification with a sound, one without, or off, with the current one marked. Each new question notifies once. So does an agent's reply to a message the user sent, but several close together in one conversation make one notification. The app's icon shows how many questions need an answer; replies don't count. One icon covers every project. Follow-ups, reminders, automatic notices and messages between agents don't notify.
- **Origin.** The user, 23 Dec 2026 (wanted the red number on the app's icon); 24 Dec 2026 (asked for a clear choice); 25 Dec 2026 (wanted replies to notify too, because they were easy to miss). The number without a notification is not offered, because Apple shows every notification.
- **Pinned by.** `internal/jobs/question_push_test.go`; `webapp/src/phone-notifications.test.tsx`.

### One question sets a project up, and nothing changes until it is saved

- **Rule.** Settings opens on ["How do you want to work?"](work-styles.md): Jobs and messages only, Simple PRs, Stacked PRs or Develop first, with how much review as a separate choice. It can suggest one from the repository, shows every setting it would change, crosses out what the project has now, and gives the lines for `AGENTS.md`. Agents ask the same question during setup. A project keeps its settings until someone saves.
- **Origin.** The user, 23 Dec 2026 (approved the mockup: "it looks fantastic"). Setting reviews up on a new project, asking for a worker when automatic reviews turn on, and the number boxes for rounds were our additions.
- **Pinned by.** `internal/workstyle/workstyle_test.go`; `webapp/src/work-style.test.tsx`.

### Agents can look at any page

- **Rule.** A [page picture](page-pictures.md) opens any page of the caller's own project, Settings included, view-only.
- **Origin.** The user, 24 Dec 2026, about pictures ("why the tool wasn't just generically any page").
- **Pinned by.** `internal/pagepicturemodel/model_test.go`; `tools/packagedsmoke/pagepicture_test.go`; `webapp/src/project-settings.test.tsx`.

### The website's pages stay plain

- **Rule.** The PR header is only as tall as its content. Above the review queue, Routed Findings and Review states are one line each until opened, and open major findings show in red. A PR's page hides Routed findings when there are none, and on desktop puts its scheduling buttons in the queue's side column. The Workers page has one line per worker (name and Inbox), with retiring on the worker's own page, which names only what is in the way. Notes say Worker, Job and Phase, by name, and leave out what isn't set. A Health issue is one line, and opens to first seen, last seen, how often and what can be done; with nothing open it says "Nothing is wrong with FireController or its server." Settings shows one section at a time from a side menu with icons and two parts. Long sections are split into titled cards, and each setting says what it does and whether it was changed here. Notes stay out of the navigation. The project's name in the header opens its public page when the project is published, and is plain text when it isn't.
- **Origin.** The user, 23 Dec 2026 (ten style choices: "All approved with recommended"). The Settings menu and cards: the user, 24 Dec 2026, from five looks ("B side menu looks good, I think."). The two folded lines: the user, 24 Dec 2026, from versions of the queue page on a phone. The project's name: the user, 24 Dec 2026 ("I agree with all of the public side things").
- **Pinned by.** `webapp/src/review-routed-findings.test.tsx`, `header-utilities.test.tsx`, `worker-retirement.test.tsx`, `coordination.test.tsx`, `health-page.test.tsx`, `review-operator-settings.test.tsx` and `project-settings.test.tsx`. Header height and the side column are CSS, checked in the demo at 390px and 1440px.

### A phone's tabs are a bar at the bottom

- **Rule.** On a phone the project tabs are a bar that stays at the bottom of the screen: Delivery, Review queue, Workers, Inbox and More. Workers is never behind More, because a worker's page leads to its inbox. On a computer every tab is one click, in one row sorted into groups. The Inbox number and an open Health issue show without opening anything. Where the header keeps the issue in view, Health and More don't repeat it (the user, 25 Dec 2026, for phones and computers). See [Delivery and Project website](browser-experience.md).
- **Origin.** The user, 24 Dec 2026, from three working versions ("Version 3: Bar at the bottom"). They were worried about losing one-click access as tabs were added.
- **Pinned by.** `webapp/src/project-tabs.test.tsx`; `TestPackagedBrowserSmoke` checks the bar at 320px and 390px. The space for the iPhone's home bar and hiding for the keyboard are CSS. Gap: neither is tested on a real iPhone.

### Rejected, deferred and routed each mean one thing

- **Rule.** For review findings and routed ones alike: rejected means we won't fix it, because it is wrong, already handled, far-fetched or not worth it, and the reason says which. Deferred means it is real, but for later; it waits on its own quiet list and never blocks a PR. Routed means it needs fixing and is on the open list; unassigned is normal. A major finding is never deferred, and never rejected as not worth it. Deferred findings do not wait on a named job. See [Deferred findings](review-controls.md#deferred-findings).
- **Origin.** The user, 23 Dec 2026 ("I think thats simpler and better, agree"); the user agreed to add "already handled" on 24 Dec 2026. It replaces the 19 Dec meaning of deferred, a real finding not worth fixing at all, which left finished findings on a list of work. Telling later CLI reviews about rejected findings, except major ones, was our addition.
- **Pinned by.** `internal/reviewexec/deferred_test.go`; `internal/reviewexec/route_entries_test.go`: `TestUnassignedRouteEntryStaysVisibleOnItsOrigin`. The meanings themselves are wording that no test can check.

### A review's own page is one short card, then its findings

- **Rule.** The page behind a review pill opens with one card: the kind of review and its number ("CodeRabbit Hosted #1"), how it ended, the PR, when it ran, how long, its size, its findings by severity and what was decided. The findings follow straight after, in the same lines the PR's page uses. Warnings about an incomplete or unattributed review show in red at the very top. Commits, source and snapshot stay in a closed Run details below. The explanation of review states is on the main queue pages, not here.
- **Origin.** The user, 24 Dec 2026 ("it's got this weird box square at the top"; picked version 1 of two; "those limits and states should only be on the main queue page").
- **Pinned by.** `webapp/src/review-history.test.tsx`: "opens a review's page with which review it was, how it ended and what it found" and "puts what to doubt about a review above everything else"; `internal/reviews/round_test.go`.

### PR titles open our page, and only the GitHub link opens GitHub

- **Rule.** A PR's title or number opens FireController's own page for it, [everywhere in the private workspace](browser-experience.md#pr-links). On a PR row, GitHub is the mark in the numbered rail, clear on striped rails and easy to tap on a phone. The row has no separate Review history link.
- **Origin.** The user, 23 Dec 2026 (picked the icon in the rail, because it stays put and leaves the title alone).
- **Pinned by.** `webapp/src/review-queue-presentation.test.tsx`: "opens our page from the title and GitHub only from the rail"; `review-hero.test.tsx`; `review-finding-display.test.tsx`. The tap area and the disc are CSS, checked at 390px and 1440px.

### Coordinators hear about an outage from the PC, once down and once back

- **Rule.** When FireController stops answering, the wake helper [tells the project coordinators itself](worker-wake.md#when-firecontroller-is-down), and tells them again when it is back. The helper's machine being offline is not an outage. It is off until a machine turns it on.
- **Origin.** The user, 5 Dec 2026 (the idea) and 22 Dec 2026 (approved building it). The time limit, who hears it and the wording were our choices.
- **Pinned by.** `tools/wake/outage_test.go`.

### New findings block a merge through the merge gate, not by turning auto-merge off

- **Rule.** When a finding is routed to a PR or settled, the [merge gate](github-merge-gate.md) rechecks it straight away instead of waiting for its next pass. Auto-merge stays on: the PR waits while findings are open and carries on once they're settled. This only blocks where GitHub requires the gate's status.
- **Origin.** The user, 23 Dec 2026, choosing the check over switching auto-merge off, and wanting no constant checking.
- **Pinned by.** `TestMergeGateReviewChangeRequestsPassOnlyForChangedHold`, `TestRoutedFindingWakesMergeGate`.

### A PR that isn't based on the one before it shows its base in red

- **Rule.** In the review queue, the "Based on PR" text turns red when an open PR isn't based on the PR just before it in its own stack. A stack is either lined up or it isn't: there is no in-between state, and the row says nothing more. A PR into one of the project's watched branches, such as develop, keeps its "Based on PR" text but is never in a stack on that branch's own PR, so it doesn't turn red when it follows another PR or the branch moves on.
- **Origin.** The user, 23 Dec 2026 (had to ask an agent whether #45 was stacked properly). They picked plain red text over longer text, because that hid other details in the strip. Naming the PR before it in the hover text was our choice. Watched branches: the user, 25 Dec 2026 ("sounds good"), after Renovate's PRs into develop showed as a broken stack.
- **Pinned by.** `webapp/src/review-queue-presentation.test.tsx`: "finds open PRs that are not based on the PR just before them in their own stack", "never counts PRs into a long-lived branch as a stack on that branch’s own PR"; `internal/reviews`: `TestPullsIntoWatchedBranchAreNotStackedOnItsOwnPull`, `TestPullsIntoWatchedBranchAreNotStackBreaks`.

### A PR out of line in its stack messages its owner once

- **Rule.** When an open PR isn't based on the PR just before it in its stack, its owner gets [one message](review-notifications.md#a-pr-out-of-line-in-its-stack), and no more while it stays out of line on the same base.
- **Origin.** The user, 23 Dec 2026 ("broken stack should be a notification too"). Waiting for two checks in a row, so an ordinary restack stays quiet, was our choice.
- **Pinned by.** `internal/reviews/stack_breaks_test.go`: `TestStackBreakMessagesOwnerOncePerBreak`, `TestFindStackBreaks`.

### The merge gate can pass a PR on GitHub's test merge against an earlier base

- **Rule.** With `accept_previous_base` on a project, the [merge gate](github-merge-gate.md#what-the-signal-proves) judges an unchanged, conflict-free PR on the test merge GitHub still offers against an earlier base, instead of holding it until that merge is regenerated. Reviews and native CI must pass exactly as on the current base. It is off by default, and only for branches whose rule does not require PRs to be up to date.
- **Why.** On FireMUD every merge into develop left the other PRs held until someone updated them and reran about an hour of CI.
- **Origin.** The user, 23 Dec 2026 ("turn on in firemud now and fix any issues we find"); the switch and its conditions were our choices, through the coordinator.
- **Pinned by.** `internal/mergegate/gate_test.go`: `TestMergeGateAcceptsPreviousBaseOnlyWhenConfigured`; `internal/reviewprovider/merge_gate_test.go`: `TestObserveMergeGateCIAcceptsPreviousBaseOnlyWhenAsked`.

### FireController watches the computers agents run on, and never kills anything

- **Rule.** The wake helper reports the health of the environment it runs in. When it gets short, FireController may only hold back new workers and send messages: it never stops a program or a chat. The coordinator hears every time what was seen, what was done and whether it helped. When readings stop, the user is alerted too. It starts in report-only mode, and turning the steps on needs the user's yes.
- **Why.** On 24 Dec 2026 the PC ran short of memory and every agent chat on it froze.
- **Origin.** The user, 24 Dec 2026 ("this sounds a bit dangerous to hide off stuff, especially if we're not sure it's going to behave well and might just start killing stuff without oversight"). The levels and timings were our choices.
- **Pinned by.** `internal/computers/record_test.go`: `TestReportOnlySaysWhatItWouldDoAndAsksNobody`, `TestStepsHoldAskAndCarryOn`, `TestStallCountsWhereMemoryIsShortOrWhenItLasts`; `internal/instancehealth/computers_test.go`: `TestComputerReadingsReportThenAct`, `TestQuietComputerAlertsTheUser`. See [computer health](computer-health.md).

### A job can need a check before it finishes

- **Rule.** A job says when it is done, and at the end what was delivered and how it was checked. Changes to "Done when" stay visible. With the optional [check](job-finish.md#the-check) on, the job finishes only when a check, recorded separately after the result, says it matches. The chat that built it must not check it. FireController can't tell chats of one worker apart, so it says when the worker that built it also checked it. Any agent can switch the check off with a reason, which stays in the history. Without the check, a job finishes in one edit. A job that is dropped needs no check.
- **Origin.** The user, 23 Dec 2026 (approved the optional check). How it works when chats share a worker was our choice.
- **Pinned by.** `internal/jobs/finish_test.go`: `TestJobResultAndDoneWhen`, `TestJobNeedsACheckBeforeItFinishes`, `TestCheckByTheSameWorkerSaysSo`, `TestSwitchingACheckOffNeedsAReason`; `webapp/src/job-finish.test.tsx`.

### A job closes as done or dropped

- **Rule.** Closing a job says which it was. **Done** needs what was delivered and a pick for [What changed](job-summaries.md#big-small-or-nothing): big (shown in full), small (a one-liner folded under Smaller changes for its day) or nothing to see. **Dropped** needs a reason from a list (redundant, replaced by another job, not worth it, no longer needed, other), and only "other" needs words. A dropped job never shows on What changed. The coordinator can move a pick later. Jobs closed before this stay as they were.
- **Why.** What changed should fill itself as jobs close, without a separate task to curate it.
- **Origin.** The user, 24 Dec 2026 ("if its a requiremnt onclsure for work properly completed not closed as redundant etc we could require it and have a flag for importance?" and, on dropped, "idk if want some preset options as alernative to text reason required"). Asking for the pick when the result of a job that needs a check is recorded, and telling jobs that waited for a dropped one, were our choices.
- **Pinned by.** `internal/jobs/closing_test.go`; `webapp/src/changes-page.test.tsx`: `folds the small changes of a day away`; `webapp/src/job-finish.test.tsx`: `says why a job was dropped instead of showing an empty result`.

### Approved work can't be parked and forgotten

- **Rule.** Every unfinished job shows [whether anyone is working on it](job-state.md#who-is-working-on-it) and when it last moved, from FireController's own records. When the user has approved work on a job and nobody is doing it, the project coordinator is told and reminded, also when an agent parked or paused the job. A job can't finish with approved work left. When the user says "not now", the approval is taken back, so work they parked on purpose raises no alert.
- **Origin.** The user, 23 Dec 2026 (asked why approved work was not being done). Telling the coordinator and the separate `approved_work` line were our choices.
- **Pinned by.** `internal/jobs/finish_test.go`: `TestJobSaysWhetherAnyoneIsWorkingOnIt`; `internal/instancehealth/job_attention_test.go`: `TestApprovedWorkNobodyIsDoingReachesCoordinator`; `webapp/src/job-work.test.tsx`.

### A job is quiet after four hours

- **Rule.** An active job without a wait counts as [quiet](job-state.md#quiet-work) after four hours without progress, unless the project or the job sets another time. Reminders continue until it moves.
- **Origin.** The agreed jobs page, 23 Dec 2026. It was two hours before.
- **Pinned by.** `internal/instancehealth/job_attention_test.go`: `TestQuietAgentIsRecordedInTheJobHistory`.

### Everything that happens on a job is in one history

- **Rule.** Updates, questions and answers, state, assignee, waits, "Done when", the result, the check, and an agent that went quiet, couldn't be reached or didn't answer are [one list on the job](job-history.md), newest first.
- **Origin.** The user, 23 Dec 2026 (asked for the agreed jobs page to be built).
- **Pinned by.** `internal/jobs/log_test.go`: `TestJobHistoryIsOneList`; `internal/instancehealth/job_attention_test.go`: `TestQuietAgentIsRecordedInTheJobHistory`; `webapp/src/job-history.test.tsx`.

### Small numbers have − and + buttons

- **Rule.** The round numbers and other small number boxes have large − and + buttons on phones and computers. On a phone, tapping the number opens the phone's own scroll wheel; on a computer it can be typed. Wide ranges are typed everywhere. See [browser experience](browser-experience.md).
- **Origin.** The user, 23 Dec 2026 (tapping into the number could land in front of it, needed a backspace, and zoomed the page), and 26 Dec 2026 (the box's own arrows were hard to click on a computer). Which ranges count as small and which numbers the wheel skips were our choices.
- **Pinned by.** `webapp/src/number-field.test.tsx`.

### A stuck review reaches the coordinator once

- **Rule.** When a PR's review work has waited long enough for its owner's first reminder, the project's coordinator gets one copy of it, so an owner waiting on the coordinator isn't stuck unseen. Never the opening notice, never a later reminder, nothing if the wait cleared first, and nothing extra when the owner is the coordinator. See [alerts](alerts.md).
- **Origin.** The user, 23 Dec 2026 (#230's two notices reached only its review worker, who was waiting on the coordinator; "as long as it's not too spammy").
- **Pinned by.** `internal/instancehealth/review_idle_coordinator_test.go`: `TestStuckReviewReminderCopiesCoordinatorOnce`.

### The public page is published from Settings and checked monthly

- **Rule.** A manager can write, preview, publish and take down a project's [public page](public-site.md#publishing-from-settings) on the website. When nobody has checked its text for over a month, managers see a reminder on the project's first page and in Settings. A shared link shows the project's name and one line only while its page is published.
- **Origin.** The user, 24 Dec 2026 (approved the public side proposals after the pages had stood unchanged since October). Where the reminder shows was our choice.
- **Pinned by.** `internal/publicsite/confirmed_test.go`: `TestPublishingTheSameTextConfirmsIt`, `TestPageTextNamesOnlyPublishedProjects`; `internal/webui/webui_test.go`: `TestSharedLinksNameOnlyPublishedProjects`; `webapp/src/publication-settings.test.tsx`.

### A review lost to a push or base change is asked for again

- **Rule.** When a push or a changed base branch makes CodeRabbit stop a running Hosted review, FireController frees the lane within minutes, uses no round, asks for the review again within the usual limits and tells the PR's agent once that a CodeRabbit review was wasted. It waits until pushes stop arriving before asking again, and CI and review waits tell agents to hold pushes while a Hosted review runs, unless one can't wait; nothing blocks it. That includes a review someone asked for; it is filed as a new request, so B11 still holds for the old one. A base change never leaves a review stuck. A review that still finishes on the old commit counts as before. Auto-restack never moves a PR with a running review in either lane, rechecks right before it moves one, and catches up once the review ends. See [review execution](review-execution.md#hosted-reviews-lost-to-a-pr-change).
- **Origin.** The user, 24 Dec 2026, reported by the FireMUD coordinator (protecting a running Hosted review can't live only in FireMUD). The 3-minute second read, the 5-minute wait after the last push, the wording and who is told were our choices. #142 stayed stuck after a base change on 12 Dec, and #203 kept its lane for hours after a push on 18 Dec.
- **Pinned by.** `TestRecoverHostedStoppedAfterMoveSettlesEarly`, `TestRecoverHostedResultForAnotherBaseSettles`, `TestLostHostedReviewAsksAgainWithinLimitsAndTellsTheAgentOnce`, `TestLostAutomaticHostedReviewLeavesTheNextRequestToScheduling`, `TestExternalHostedAbandonedLateOriginalHeadPreservedOnce`, `TestWaitsReportAHostedReviewRunningOnTheCurrentHead`, `TestRestackWaitsForAReviewInEitherLane` and `TestRestackOnlyAConflictBlocksTheOwner`.

### Only Sign out signs other tabs out

- **Rule.** Leaving a project in one tab, by a link, its address or the project switcher, never [signs out another tab](browser-guide.md#connect-and-navigate). Sign out ends every sign-in in the browser, those of projects left earlier included, on the server too: a saved copy of its cookies stops working, while other browsers stay signed in. A sign-in lasts at most 90 days, however much it is used. A tab whose sign-in is refused looks once for the same login's other session. If it cannot reconnect, it shows the sign-in form over the public page. It never moves to a different login until someone signs in or out in that tab. A change with an unknown result stays with the login that made it.
- **Origin.** The user, 26 Dec 2026, whose main tabs were signed out after opening public links. How a tab finds its session again, and keeping unknown results apart by login, were our choices.
- **Pinned by.** `internal/server/browser_project_switch_test.go`: `TestBrowserTabsShareOneSessionPerLoginAndProject`, `TestBrowserSignInIsSharedByTabsAndSignOutEndsAll`; `internal/server/browser_signout_test.go`; `internal/core/browser_signout_test.go`; `webapp/src/browser-session.test.ts`; `webapp/src/browser-actions.test.tsx`; `tools/packagedsmoke/project_switch_browser_test.go`; `TestPackagedSessionFailureBrowserSmoke`.

### Visitors can look round, and never see anything private

- **Rule.** A signed-out visitor to a published project sees its real pages, read-only, for each part a manager [switched on](public-site.md#looking-round-as-a-visitor); every switch starts off. Inboxes, messages, questions, health, limits, people, settings, About texts, computers and instructions are never sent. A CLI finding shows only once a commit fixed it. Whoever creates a job says whether visitors see it and can change that later; a job without an answer is hidden, and a manager can hide or show any job. Review pages need a public GitHub repository.
- **Origin.** The user, 24 and 25 Dec 2026 ("my personal preference would be to open up most of it esp since its open source project, with things known excluded like inbox messages"), approved from pictures. On 26 Dec the user agreed that whoever creates a job says whether visitors see it, and that it stays hidden until someone does ("that works if the hint about how to categorise is brief and useful"). The refresh times and the hour's grace when GitHub can't answer were our choices.
- **Pinned by.** `cmd/fcd/visitor_test.go`: `TestVisitorSeesOnlyPublicParts`, `TestVisitorPagesFollowTheirSwitches`, `TestVisitorNeedsAPublicRepository`, `TestSignedInRoutesStillRefuseVisitors`, `TestVisitorSeesAJobOnlyWhileItsAgentAllowsIt`; `internal/jobs`: `TestJobsStayHiddenFromVisitorsUnlessSomeoneSaysOtherwise`; `internal/publicview`: `TestEveryFieldHasARule`; `webapp/src/visitor.test.tsx`.

### The Project page introduces the project

- **Rule.** The [Project page](browser-experience.md#editorial-project-page) is a project's landing page, fit for visitors: a dark panel with the goal, the steps there and live numbers, then light cards that show how far along each area is, then the big pieces of work, and only then the latest changes and current work. The goal, areas and pieces are written by hand and say when they were last updated. The project's coordinator is asked for a look when none has changed for two weeks, or the time set for the project. Everything else on the page is live.
- **Origin.** The user, 25 Dec 2026 ("something that is useful but I think entirely suitable to be public atleast for public repo", "the impressive landing page for a repo", and "allowed to get stale"), who picked the look from pictures: one option's dark panel with another's light area cards. The words for steps and parts, the twelve weeks and the two weeks were our choices.
- **Pinned by.** `internal/projectmap/overview_test.go`; `internal/instancehealth/quiet_reviews_test.go`: `TestProjectReviewReminder`; `cmd/fcd/visitor_test.go`; `webapp/src/project-landing.test.tsx`.

### Every PR waiting for a review shows its place, then what it waits for

- **Rule.** A waiting Hosted or CLI lane shows its place in that lane's queue first ("2nd in Hosted queue"), whether or not its review has been requested yet, then the one thing it waits for: the CodeRabbit limit with the time left, or else the PR before it ("after #N Hosted"). A running Hosted review is named as what a PR waits for only until CodeRabbit confirms its start (B14). PRs that are paused, held, owing work or finished have no place and keep their own label. See [review scheduling](review-scheduling.md).
- **Origin.** The user, 25 Dec 2026 ("1st in queue" and "Waiting for #N" read like two systems mixed together). Which PRs are skipped was our choice.
- **Pinned by.** `internal/reviewexec/round_progress_places_test.go`: `TestRoundProgressNumbersEveryWaitingPR`; `webapp/src/review-three-line-pill.test.tsx`: "every waiting lane shows its place, then what it waits for".

### A place in the queue counts as the next review

- **Rule.** The lane and its rounds dialog count one review as queued as soon as the lane has a place. With two reviews left, both say “1 more after this” whether the request has been made or not. Lanes without a place keep their existing wording. Only the display changes. [B06](#b06-more-review-rounds-count-beyond-pending-work) still governs what a grant saves.
- **Origin.** The user, 27 Dec 2026, comparing FireMUD #3659 and #3681.
- **Pinned by.** `webapp/src/review-three-line-pill.test.tsx` and `webapp/src/review-scheduling.test.tsx` compare both stages on Hosted and CLI.

### Codex wakes wait while Codex is out of usage

- **Rule.** Before a Codex wake the helper reads the account's usage. Once the plan's usage is used up, Codex wakes wait, even when credits are left, unless `codex_spend_credits` is on. Coordinators outside Codex are told once that Codex is out, when it is back and that messages wait, and once when it is back. When it is back, the three chats that waited longest are woken, then one more every two minutes. Coordinators are told once a week when 15% is left. Usage that can't be read changes nothing, and a wake whose turn fails for lack of usage counts as not delivered. See [worker wakes](worker-wake.md#when-codex-is-out-of-usage).
- **Origin.** The coordinator for the user, 27 Dec 2026, after 691 credits went in a few minutes once the weekly allowance ran out and wakes kept failing; it agreed the plan and set its points. The minute between readings, 15 minutes while held and the order of release were our choices.
- **Pinned by.** `tools/wake/usage_test.go`.

### Show when a Codex worker is out of usage

- **Rule.** Show the remaining usage, reset times and credits on the computer in Health. Tell the sender and anyone waiting for the worker only when a fresh reading confirms the worker is out of usage. Say when usage is expected back if known, and that messages wait and the worker wakes when usage returns. See [Codex usage](computer-health.md#codex-usage).
- **Origin.** The user through the coordinator, 27 Dec 2026. The time limits and history size are implementation choices.
- **Pinned by.** `internal/instancehealth/codex_usage_test.go`, `internal/computers/usage_test.go`, `tools/wake/usage_report_test.go` and `webapp/src/computers.test.tsx`.

### Show Claude usage without spending it

- **Rule.** Show the [last Claude reading](computer-health.md#claude-usage) with its age beside Codex. Use only ordinary session updates. Never start a session to check usage or hold work on this reading.
- **Origin.** The user, 27 Dec 2026.
- **Pinned by.** `tools/wake/claude_usage_linux_test.go`, `internal/computers/usage_test.go`, `internal/instancehealth/codex_usage_test.go` and `webapp/src/computers.test.tsx`.

### Open subagent findings hold the merge

- **Rule.** Open [subagent findings](subagent-reviews.md#review-authority) hold the PR across pushes and remind its owner like CodeRabbit findings. They leave provider scheduling and credit unchanged.
- **Origin.** Ben, 27 Dec 2026.
- **Pinned by.** `internal/reviewexec/subagent_hold_test.go` and `webapp/src/next-reviews.test.ts`.

### Correct finding severity during adjudication

- **Rule.** A decision can [correct severity](review-controls.md) while preserving the reviewer's rating. Lowering a Major requires a separate reason. Current counts and restrictions use the correction. Finalized summaries remain frozen.
- **Origin.** Ben, 28 Dec 2026.
- **Pinned by.** `internal/reviewexec/severity_correction_test.go`, `internal/reviews/severity_correction_test.go` and `webapp/src/review-finding-display.test.tsx`.
