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

- **Current checkout:** review blocks and stopped requests are inspected through [retained review operations](review-operations.md#discovery-and-compact-status). If someone must act, notify them explicitly.

### B03 The health banner shows real faults only

- **Rule:** the health list, banner and phone pushes show real faults. Agent work waits (owned conditions) stay off them. The opt-in, non-critical "stuck work" line includes eligible front-of-queue PR waits and stalled reviews. Overdue job or launch conditions were historical donor behavior, not inputs to this checkout's `stuck_review_operation` projection. See [quiet-work status](job-state.md#quiet-work) and [instance health](instance-health.md). In this checkout the browser health banner, including its stuck-work content, is visible only in the operations-home project with authorized browser access. See [browser health access](browser-guide.md#connect-and-navigate).
- **Why:** a banner full of normal waits hides the faults that need Ben.
- **Origin:** a375cfd0 (11 Dec 2026); project scoping, Ben 20 Dec 2026 ("same user" sees platform alerts everywhere; stuck jobs are not platform alerts).
- **Pinned by:** `internal/instancehealth/instancehealth_test.go`: `TestFaultStopAlertsOnlyForRealFaults`, `TestBlockedReviewRemindsOnlyTheOwner`; `webapp/src/health-banner.test.tsx`: "shows front-of-queue stuck work as its own non-critical line, without health issues".

### B04 A stack is a queue; the merge gate judges only its front PR

- **Rule:** stacked PRs are reviewed in configured stack order. Inspect the front PR's retained review and CI state separately; the donor GitHub merge-gate publisher is not included.

### B05 GUI times are relative

- **Rule:** ordinary timestamps in the website show relative ages ("5m ago", "Requested 3m"), never clock times; the precise time is on hover or in source details. Raw kinds, IDs and timestamps stay out of the banner.
- **Why:** a relative age answers "how long has this been waiting" at a glance, in any time zone.
- **Origin:** 70b0f57c (19 Oct 2026, shared `relativeAge`); banner and issue text b8bb19a6 (6 Dec 2026).
- **Pinned by:** `webapp/src/relative-time.test.tsx`: "distinguishes unknown, future, recent and older dates"; `webapp/src/health-banner.test.tsx`: "shows plain labels and relative times, never raw kinds, IDs or timestamps".
- **Current checkout:** review attempt badges, review-round ages and the health banner use relative ages; worker activity, inbox and conversation messages, coordination views and map records still display locale-formatted clock times. This is an implementation gap, not a change to the rule above.
- **Gap:** no test establishes the relative-age rule across the remaining views.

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

- **Rule (historical donor):** the controller exposed the original comments from an unreadable Hosted review both through the raw-comment tool and on the PR page for manual recording. Each case was intended to become a parser fix with a test.
- **Current checkout:** the bounded [unread Hosted review recovery](hosted-settlement.md#unread-hosted-reviews) is the raw-comment read (`reviews hosted-unread`, `review_hosted_unread_read`). The PR page shows retained review facts and the exact-attempt Hosted diagnostics, not raw provider comments. Keep the original PR, round, file and line provenance when recording findings; the recovery procedure owns capture availability, omitted comments, truncated bodies and release precautions. This read does not invoke AI or use an AI API key.
- **Why:** an unread review used to hold its lane with nothing a person or agent could act on.
- **Origin:** b8f35df7 (11 Dec 2026).
- **Pinned by:** `internal/reviewexec/hosted_unread_comments_test.go`: `TestReadUnreadHostedShowsTheRawReview`; `internal/reviewruntime/hosted_unread_comments_test.go`.

### B09 Every controller fault carries a plain-lookup triage bundle

- **Current checkout:** [Instance health](instance-health.md) reports retained faults. Controller fault triage bundles are not part of this checkout.

### B10 Auto-restack is off by default and silent on success

- **Current checkout:** this checkout has no automatic restack control. Verify current source and parent identity through the [review source contract](review-source.md).

### B11 A stale review request is replaced or reported, never silently rebound

- **Rule:** a review request stays pinned to its exact head. A queued, undispatched automatic request whose PR head moved is cancelled as soon as the PR's metadata read shows it, and the scheduler asks for the current head. An explicit request is never moved or cancelled for a new head; it ends held `target_changed` at preparation; inspect the [retained operation](review-operations.md#discovery-and-compact-status) instead of waiting for a notice.
- **Why:** a request authorizes one comparison (overrides, quota baselines and markers are bound to it); waiting for its turn lost the lane's slot, and stale explicit requests went unnoticed.
- **Origin:** pinning 61e982b4 and e3e52656 (1-2 Nov 2026); retire and notice added 12 Dec 2026.
- **Pinned by:** `internal/reviewexec/moved_head_retire_test.go`: `TestMovedHeadRetiresOnlyQueuedAutomaticRequests`.

### B12 Wake enrollment without a manager step (historical donor)

- **Current release:** an instance administrator approves the worker's exact self-claim. Run one helper for each selected project and host. Follow the [current wake enrollment procedure](worker-wake.md).

### B13 Watched branches are picked at project setup, never derived

- **Rule:** the branches whose head CI raises a `branch_ci_failed` health alert are each project's own explicit list, picked at project setup (usually `main` and `develop`) and changed only by a project writer. Nothing is added automatically, for example from the base branches of queued PRs.
- **Why:** FireController is generic: each project decides which of its branches matter, and a derived list would watch branches nobody chose.
- **Origin:** Ben, 12 Dec 2026, after FireMUD develop broke unnoticed.
- **Pinned by:** `internal/instancehealth/branch_ci_test.go`: `TestWatchedBranchCIAlertsOperators`.

### B14 Hosted dispatch is serial until CodeRabbit confirms the run, then moves on

- **Rule:** automatic Hosted dispatch preserves repository queue order: an earlier eligible queued request retains its turn even while its timer is not due. A provider review's visible start is not itself an allowance reply for the next request. A request whose own query meets an independently proven CodeRabbit cooldown retains its original operation with the stated retry deadline. After that deadline it waits its turn behind earlier PRs and other admission holds. This checkout does not promise an automatic retry for a request stopped before posting by an account chat cooldown; inspect the [retained operation](review-operations.md#discovery-and-compact-status) to see whether it has a timer.
- **Why:** paid and trial plans allow more than one review at a time; serial one-at-a-time reviews waste them, while a one-per-hour plan must not spam allowance queries.
- **Origin:** Ben, 12 Dec 2026.
- **Current checkout:** the [automatic Hosted scheduling contract](review-scheduling.md#automatic-hosted-requests) retains the lane hold while an operation is active, even after confirmed provider activity. The heading records the decided behavior, not a promise that this checkout releases the lane at confirmation.
- **Pinned by (canonical integration, not present in this checkout):** [`internal/reviewexec/hosted_confirmed_running_test.go`](https://github.com/FireController-FireDevOps/FireController/blob/0d222757736a2cd9a01dcd39a0b2e89d1b8600f0/internal/reviewexec/hosted_confirmed_running_test.go): `TestHostedLaneStaysSerialUntilFrontRunIsConfirmed`, `TestHostedCooldownHoldsTheWholeLane`, `TestHostedChatCooldownHoldsTheLaneThenRetriesTheStoppedFront`; [`internal/reviewexec/reservation_scope_test.go`](https://github.com/FireController-FireDevOps/FireController/blob/0d222757736a2cd9a01dcd39a0b2e89d1b8600f0/internal/reviewexec/reservation_scope_test.go): `TestReservationScopeHostedConfirmedRunReleasesAccount`.

### B15 One request provisions a worker and queues its chat

- **Current checkout:** create the worker and its private connection separately through [onboarding](onboarding.md). Automatic worker chat creation is not part of this checkout.

### B16 Full race is the default at the front and on protected branches

- **Rule:** a same-repository PR whose base is another PR branch (a middle stack PR, ready or draft) runs the light checks (source/browser, packaged qualification, container, Windows smoke) with no race and no macOS, and reports `stack-validate`. Every PR into `main` or `develop`, every fork PR and every `develop` and `main` push run all twelve race shards and macOS. The required `validate` check on a main-bound PR requires full race on its merge. Qualifying documentation-only pushes can skip race and native smoke; qualifying documentation-only middle-stack PRs can also skip packaged qualification and Windows smoke. [CI selection](../tools/ci/README.md#go-race-scope) defines eligibility.
- **Why:** each PR is raced in full once it reaches the front, before it can merge, so racing it earlier in the stack repeats the same work; `develop` and `main` pushes still catch anything a light run misses.
- **Origin:** Ben approved changed-package race on 12 Dec 2026 and replaced it with no race on middle PRs on 18 Dec 2026, because changed-package race still ran nearly the whole suite. On 19 Dec 2026 Ben approved front-full, middle-light for the stack; the deepest-PR full run was dropped because it needed a write-token default-branch workflow that `main` keeps report-only.
- **Pinned by:** `tools/ci/test_validate_ci.py` `test_light_mode_is_limited_to_verified_stack_pr_shape`; `tools/ci/test_development_checks.py` exercises the required validation gate.

### B17 A proven-ended CLI attempt releases its PR when its capture cannot be decoded

- **Rule (historical donor).** FireController releases the PR reservation after durable process-exit proof and a definitive decoder refusal on the original retained bytes. It keeps the raw capture, original accounting and an audit of the settlement. A transient read refusal keeps the hold. The settlement grants zero review credit.
- **Current checkout.** A retained CLI parser refusal can remain uncertain as `capture_invalid`, retaining the PR reservation even after process exit is recorded. The restart settlement selector does not settle that reason; raw recovery may re-evaluate the original capture but does not promise automatic release after a definitive decoder refusal. See the [CLI recovery boundary](review-execution.md#cli-adapter). No incomplete capture earns review credit.
- **Origin.** Ben, 12 Dec 2026.
- **Pinned by (historical donor).** `TestUnreadableCLISettlementRequiresExitAndPreservesCustody` and `TestCLICaptureRecoveryDistinguishesDecoderAndReadRefusals`.

### B18 Oversized PRs hold before a review attempt (historical donor)

- **Rule (historical donor):** automatic Hosted and CLI selection held a PR above the project file ceiling as **Too many files** before creating a review attempt. A comparison at or below the ceiling was eligible again under the ordinary checks. The [historical donor review-execution contract](https://github.com/FireController-FireDevOps/FireController/blob/61b501b1c5a3d5cffe3a6996a0588eca085c2782/docs/review-execution.md) describes its explicit per-request override.
- **Current checkout:** automatic selection first creates a `preparing` attempt. Both Hosted and CLI then prepare the exact workspace and count its changed files. An oversized comparison holds the attempt with reason `project_file_limit` before obtaining review allowance or dispatching a review; it does not imply that no attempt exists. A comparison at or below the ceiling passes this particular guard, subject to ordinary checks. This checkout’s [review execution](review-execution.md) describes the current project ceiling; it does not promise the donor override.
- **Why:** operators should see the size hold before automatic review work is spent.
- **Origin:** Ben, 12 Dec 2026.
- **Pinned by (historical donor):** `internal/reviewexec/file_limit_override_test.go` checks both lanes, zero attempts, selection at the cap, a smaller comparison after a push and the explicit override. `webapp/src/review-fronts.test.ts` checks the label while a later PR is up next.
- **Pinned by (current checkout):** `internal/reviewruntime/newworkspace_preparation_test.go` checks the file-ceiling refusal with reason `project_file_limit` and no allowance or review work.

### B19 A person-facing job blocker alerts the job creator

- **Current checkout:** person and text blockers create no automatic notice or reminder. Send an explicit inbox message to the responsible person; see [blocker notices](job-state.md#blocker-notices).

### B20 Health has its own tab

- **Current checkout:** the operations-home project can show a Health tab; see the [browser guide](browser-guide.md#connect-and-navigate) for access and resolution requirements. The page has issue filters, a copyable handoff and an authorized resolution with a note.

### B21 Retiring a worker hands pending messages to the retirer

- **Current checkout.** Unacknowledged incoming messages block retirement and must be handled explicitly before retrying. See [the current retirement procedure](worker-retirement.md#clear-unfinished-work-first).

### B22 Restore proof and offsite batch wait for each other

- **Current checkout:** follow the [managed backup contract](backups.md) and preserve storage custody. The host-side restore-proof and deployment helpers are not part of this checkout.

### B23 Claude.ai routine wakes coalesce per worker

- **Current checkout:** use the [Codex worker wake procedure](worker-wake.md) for supported wake enrollment; Claude wake enrollment is not included.

### B24 Review dispatch holds stop new provider work

- **Current checkout.** There is no dispatch-hold control; see the availability boundary in [operator settings](settings.md). Feature-specific controls are not substitutes for these holds.

### B25 Optional review facts sit below the desktop slots

- **Current checkout:** the donor Delivery layout is not part of this checkout. See [browser implementation status](browser-experience.md#implementation-status).

### B26 Worker chats start in the project's main checkout

- **Current checkout:** the [onboarding procedure](onboarding.md) registers a worker and its connection; automatic chat creation is not included.

### B27 Inbox reminders use the worker's existing wake

- **Rule (historical donor).** Revisit pending inbox messages after an hour and every four hours thereafter. Coalesce reminder and arrival attention into one wake and build the digest at delivery. The acting worker’s CLI and MCP inbox lists start with the same pending summary line. [Worker wakes (historical donor)](https://github.com/FireController-FireDevOps/FireController/blob/61b501b1c5a3d5cffe3a6996a0588eca085c2782/docs/worker-wake.md#wake-rule) owns that donor design.
- **Current checkout.** The [Codex worker wake procedure](worker-wake.md) coalesces eligible pending attention for the bound worker and sends one fixed reminder to check the inbox and assigned jobs, not a digest of message or job contents. Read the work directly in FireController; a wake does not acknowledge it.
- **Pinned by (historical donor).** `TestInboxReminderCoalescesAndStopsOnAcknowledgment`, `TestWakeDigestUsesCurrentPendingInboxAndGroupsNotices`, `TestRemoteConnectorEvents` and `TestPendingInboxDefaultsFindUnhandledBehindHandledHistory`.

### Reports clear on read and questions stay open until resolved

- **Rule (historical donor).** A recipient's [worker report](https://github.com/FireController-FireDevOps/FireController/blob/61b501b1c5a3d5cffe3a6996a0588eca085c2782/docs/local-api.md#durable-messages) clears when the bound recipient opens it with write access. Questions remain pending until the recipient answers in the thread or closes them as obsolete with a reason. Bulk receipt operations skip open questions. The inbox and wake summaries count open questions separately. In this checkout, [durable message reads](local-api.md#durable-messages) leave seen and acknowledgment state unchanged. Use the explicit receipt action for the state you intend to change.
- **Origin.** Ben, 13 Dec 2026.
- **Pinned by.** `TestMessageKindLifecycle` and `TestMCPMessageKindRoundTrip`.

### B28 Schema changes made a fresh managed backup due at startup (historical donor)

- **Current checkout:** the [managed schedule](backups.md#managed-scheduling-and-retention) preserves a future due time on restart when the current generation and configuration are unchanged; a schema change alone does not make the backup immediately due.

### Deploy requests a safe stop for running backups

- **Current checkout:** the deployment helper is not included. Follow [hosting](hosting.md) and the current [backup contract](backups.md); do not assume an automatic deploy cancellation or handoff.

### B29 The merge gate explains review holds

- **Current checkout:** the donor GitHub merge-gate publisher is not included. Inspect [review readiness](reviews.md) and [required CI](review-ci.md) independently.

### B30 The merge gate uses retained review lane completion

- **Current checkout:** inspect retained round controls and unresolved review work using [review readiness](reviews.md) and [round controls](review-round-controls.md). The donor GitHub merge-gate publisher is not included.

### B31 The merge gate checks review lanes and native CI

- **Current checkout:** inspect [review readiness](reviews.md) and [required CI](review-ci.md) separately; neither is an instruction to merge. The donor GitHub merge-gate publisher is not included.

### Typed job waits and missing work

- **Current release:** [typed blockers](job-state.md#typed-blockers) clear by identity. When the last wait clears and a blocked job returns to active, FireController emits `job.ready` for its current assignee, if it has one. This is not an inbox message and does not wake a native incoming-message wait.
- **Current checkout:** this release does not run a quiet-work monitor or send quiet-work notices; see [quiet work](job-state.md#quiet-work).
- **Origin:** Ben, 13 Dec 2026. Job dependencies originated in `c737523da`, creator notices in `3a8fdd6f9`, stuck-work visibility in `a375cfd00` and worker launches in `9a57d1a98`.

### B32 The contact feed covers watched-branch CI and verified queued merges

- **Current checkout:** watched-branch CI has its own [health notification contract](instance-health.md#watched-branch-ci). This checkout does not expose the [project roles and contact-feed controls](project-roles.md).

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

- **Separate comparison-schema contract:** installing or repairing the comparison ledger runs its backfill in one exclusive startup transaction under the [per-domain migration budget](hosting.md#startup-schema-migrations). A failed retry starts the domain from the beginning; it cannot resume a partial result. See [the comparison ledger contract](reviews.md).
- **Current route-policy schema contract:** installation backfills receiving-route facts from retained route authority before the daemon can serve. Failure rolls back the installation and blocks serving until it succeeds. See [the routing contract](review-routes.md#source-and-receiving-authority).

### B34 Lock-capable deploys hand over without a gap

- **Current checkout:** run one active SQLite service writer as described by [hosting](hosting.md). No zero-gap deployment helper or locked handover procedure is supplied here.

### B35 Routing a finding out of a PR releases that PR's merge gate

- **Current checkout:** [routing](review-routes.md#source-and-receiving-authority) preserves the original source finding and receiving obligation. Source coverage requires source finalization and satisfied receiving obligations; receiving policy also holds unresolved incoming routes. CI success cannot clear either obligation. The donor merge-gate publisher is not supplied.

### Back from PR review history resumes the queue's reading position

- **Rule.** A fresh load, reload or explicit link follows the [review queue fragment](browser-experience.md#refresh-and-reading-position). Back and Forward keep the position saved for that history entry.
- **Origin.** Ben, 13 Dec 2026.
- **Pinned by.** `TestPackagedBrowserSmoke`, at `review-history-back-scroll` and `reload-head-position`.

### The queue merge control follows GitHub state after reviews close

- **Rule (historical donor).** A project writer can merge a clean queued PR or arm and disarm GitHub auto-merge after its review closes. The control applies to every base branch. A merged row retains its merged badge and timestamp, when known, without a redundant disabled merge control. A known GitHub refusal greys out the matching action and explains why on hover. Unknown credential access leaves the control available.
- **Current checkout.** The [review workspace](review-workspace.md#implemented-boundary) provides stored review, CI and observed mergeability facts, not a merge-ready verdict or merge authority. Neither a merge control nor an auto-merge control is supplied on the queue. Keep authorization and provider merge decisions separate from the stored read.
- **Origin.** Ben, 13 Dec 2026.
- **Pinned by (historical donor).** `TestPullMergeRouteRequiresWriteAndClosedReviews`, `TestPullMergePersistsSourceAndFallsBackOnlyWhenClean`, `TestMetadataPairReportsOnlyKnownMergeActionRefusals` and `webapp/src/review-scheduling.test.tsx`.

### A running Hosted review survives source movement

- **Rule (historical donor).** A confirmed running review stays visible on its original head through parent movement, head movement and restart. After local abandonment it is shown as Abandoned, distinct from a pending review or a verified provider stop. A readable result or proven provider stop replaces its pill. If a later CodeRabbit check on the same PR succeeds and its review is imported, the still-running older check is shown as Ended without result and releases its lane. A later result can still replace the ended pill and earn its original round. A running check with a late result is informational. A validated late result earns its granted round and contributes to taper even after restacking, with one credit for an original request and its replacement.
- **Origin.** Ben, 13 Dec 2026, after FireController PR #174. In FireController #174, check 150976203550 stayed in progress on `9bc05bb` after check 150999706536 succeeded on `b770ece` and review 6318905701 was imported. On FireController #173, checks 150944546255 and 150968086711 demonstrate the same-head sequence on `53f61712`. FireMUD #3544 check 150280129862 explicitly concluded `cancelled`, which proves that the original provider check stopped.
- **Current checkout.** Importing a later Hosted result does not settle the older active attempt or release its reservation. The observed provider check may cease to reflect the latest run, but the [Hosted settlement contract](hosted-settlement.md) keeps reservation release and review credit separate from check-observation states. An older attempt remains subject to its own exact recovery or supported settlement; do not infer release from a newer import.
- **Pinned by (historical donor).** `TestStuckHostedActiveAlertsAfterAnHour`, `TestRecoverHostedUnpublishedTriggerSupersededByNewHead`, `TestExternalHostedAbandonedLateOriginalHeadPreservedOnce`, `TestHostedOldRunningCheckEndsAfterNewerImportedReview`, `TestHostedNewerExternalPublicationReleasesActiveReservationAndKeepsLateCredit` and the abandoned Hosted attempt case in `webapp/src/review-three-line-pill.test.tsx`.

### The CI pill uses one required-check window

- **Rule.** The [CI pill (historical donor)](https://github.com/FireController-FireDevOps/FireController/blob/61b501b1c5a3d5cffe3a6996a0588eca085c2782/docs/review-ci.md#queue-timing) shows queued time from the observed push and running time from the first required job start. Its estimate uses successful windows from the same required set and gate branch. Thin history omits the estimate. Missing timing evidence leaves the pending label available. The pill retains the branch and fits the existing phone cell.
- **Origin.** Ben, 13 Dec 2026.
- **Pinned by.** `TestRequiredCITimingUsesSelectedRequiredJobs`, `TestCITimingUsesRecentDistinctMatchingSamplesAcrossRestart` and the elapsed-time cases in `webapp/src/review-queue-presentation.test.tsx`.

### Delivery and Review queue have separate tabs

- **Current checkout.** The project root opens Jobs; Reviews and Project Map are separate navigation entries. There is no Delivery tab or merge-head hero. See the [current browser implementation status](browser-experience.md#implementation-status).

### Historical donor: routed findings reach the receiving PR's worker

- **Current checkout.** Routing records the route event but sends no implicit worker message. If someone needs to act, notify them explicitly. See [the current routing contract](review-routes.md#source-and-receiving-authority).

### Queue rows keep their height on phones

- **Rule.** After a new commit, each lane keeps the previous head's progress box, dimmed, until the new head's progress arrives. On phones the CI pill drops "Required" and the branch (the hover detail keeps both), and each lane shows only its latest 3 review tiles; the run count and Review history cover the rest. Scroll anchoring stays on.
- **Origin.** Ben, 18 Dec 2026 (PR rows jumped on mobile when lane boxes, CI wording and a fourth tile came and went).
- **Current checkout.** The queue renders up to six loaded review tiles per lane on phones (two rows of three); the run count and Review history cover the rest. `ReviewRunsView` does not request live progress for queue rows in this checkout, and retained progress for a changed comparison is discarded rather than shown dimmed. These are implementation differences, not changes to the decided rule above.
- **Pinned by (canonical integration).** [review-progress.test.tsx](https://github.com/FireController-FireDevOps/FireController/blob/0d222757736a2cd9a01dcd39a0b2e89d1b8600f0/webapp/src/review-progress.test.tsx) (stale box) and the queue strip test in [review-queue-presentation.test.tsx](https://github.com/FireController-FireDevOps/FireController/blob/0d222757736a2cd9a01dcd39a0b2e89d1b8600f0/webapp/src/review-queue-presentation.test.tsx) (CI wording markup). The 3-tile cut is CSS in [review-queue.css](https://github.com/FireController-FireDevOps/FireController/blob/0d222757736a2cd9a01dcd39a0b2e89d1b8600f0/webapp/src/review-queue.css), checked at 390 px with the row-shift fixture replay. The current checkout's six-tile preview is enforced by `webapp/src/review-pill-capacity.ts` and the `ReviewLane` slice in `webapp/src/App.tsx`; `webapp/src/review-pill-capacity.test.ts` pins that capacity.

### Edit popups open as a centered dialog

- **Rule (historical donor).** Every Scheduling edit popup on a PR row and the queue's Scheduling menu (Pause reviews, Close, Hosted, CLI, Scheduling) opens as one square-cornered centered dialog over a lightly dimmed page, the same wherever its button sits, on desktop and phones. A PR's dialogs open with a header naming the PR the way its row heading does. The page behind it is locked and does not move. On phones the dialog takes the full width so it fits without an inner scrollbar. Tapping the dimmed page or pressing Escape closes it.
- **Current checkout.** The donor Scheduling card and per-PR scheduling pause/resume controls are absent. See the [current scheduling procedure](review-scheduling.md) for the supported diagnostics and separate operation and round controls; these are not substitutes for an unavailable PR pause.
- **Origin.** Ben, 18 Dec 2026 (on phones the anchored popups were cut off or needed inner scrolling depending on where the row sat, and the page could shift).
- **Pinned by (historical donor).** The dialog markup check in `review-scheduling.test.tsx`. Placement and the scroll lock are CSS and checked at 390x844 and 1440x900 with the queue fixture, buttons near the top and the bottom.

### Single PRs sit above every stack without Priority

- **Rule (historical donor).** In Auto, a proven single PR (based on the delivery branch, with no children) always sorts above every stack that has no Priority, including a stack that can't be placed (for example its parent was closed). A Priority flag still moves its stack above ordinary singles. Stacks that can't be placed keep their place relative to the other ordinary stacks.
- **Current checkout.** The [stored queue](review-workspace.md#api-and-scope) sorts only proven components into their existing sortable slots (`topologyOrders`). Unresolved or otherwise unproven components retain their saved slots, even when an independent proven single is below one. Within the sortable slots, prioritized components precede ordinary components, with singles before stacks of the same priority and draft status only affecting peers. This is partial ordering, not proof that the whole queue is placed.
- **Origin.** Ben, 20 Dec 2026 (new single PRs #3586 and #3587 sat below a stack frozen by its closed parent).
- **Pinned by (historical donor).** [`internal/reviews/queue_topology_components_test.go`](https://github.com/FireController-FireDevOps/FireController/blob/61b501b1c5a3d5cffe3a6996a0588eca085c2782/internal/reviews/queue_topology_components_test.go): `TestTopologySinglesLeadEveryStackWithoutPriority`.
