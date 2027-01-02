# Jobs and messages decisions

[Behaviour register](behaviour-register.md)

## B12 Wakes are on for every worker, with no manager step

- **Rule:** a worker's own Codex wake claim is served to the machine's host wake helper with no manager opt-in, and one manager login on a machine covers every project it manages. A location claimed for a worker by another worker is never served. Worker rename needs the same write access as worker creation.
- **Why:** worker identity under a shared plugin login is honour-based, so a gate that only stops a dishonest worker adds onboarding friction and no safety. Gates stay where an honest mistake does real damage (credentials, paid reviews, project delete, health settings).
- **Origin:** manager opt-in added in 26f35964 (10 Dec 2026); removed 12 Dec 2026.
- **Pinned by:** `internal/jobs/host_wake_test.go`: `TestHostWakeAttention` (self-claim enrolled without host_wake, claim made for another worker excluded); `internal/server/worker_rename_test.go`: `TestWorkerRenamePreservesIdentityAndRequiresProjectWrite`. Gap: the helper following every managed project is proven live with `fc-wake -check`, not by a test.

## B13 Watched branches are picked at project setup, never derived

- **Rule:** the branches whose head CI raises a `branch_ci_failed` health alert are each project's own explicit list, picked at project setup (usually `main` and `develop`) and changed only by a project writer. Nothing is added automatically, for example from the base branches of queued PRs.
- **Why:** FireController is generic: each project decides which of its branches matter, and a derived list would watch branches nobody chose.
- **Origin:** the user, 12 Dec 2026, after FireMUD develop broke unnoticed.
- **Pinned by:** `internal/instancehealth/branch_ci_test.go`: `TestWatchedBranchCIAlertsOperators`.

## B15 One request provisions a worker and queues its chat

- **Rule:** a manager can create a worker, set its role, assign a new or existing job and request a Codex or Claude Code chat with one idempotency key. The launch happens on an opted-in host.
- **Why:** handing off work is routine, and a worker, job, role and chat request should not require separate setup calls.
- **Origin:** the user, 12 Dec 2026.
- **Pinned by:** `internal/jobs/worker_spawn_test.go`: `TestWorkerSpawnProvisionClaimAndReplay`, `TestWorkerSpawnExistingJobGuardAndReassignmentBeforeLaunch`.

## B19 A person-facing job blocker alerts the job creator

- **Rule:** a newly recorded person or text blocker on actionable work sends one inbox notice to the creator or, if the creator cannot be notified, the project coordinator. The worker who set the blocker is excluded. Dependency-only waits stay quiet. Repeated edits share the owned-condition schedule in B02. Clearing the last person-facing blocker, parking or completing the job withdraws its pending notice.
- **Why:** a worker waiting for a decision can go idle while the person who can unblock it remains unaware.
- **Origin:** the user, 12 Dec 2026.
- **Pinned by:** `internal/instancehealth/job_blocker_test.go`: `TestJobBlockerNotices`.

## B21 Retiring a worker hands pending messages to the retirer

- **Rule.** Retirement transfers pending incoming messages to the acting worker, or to the project coordinator when the caller has no worker. Unread and seen-but-unacknowledged messages arrive unread and each emits a new incoming event. Acknowledged history stays with the retired worker. Retirement requires project write.
- **Why.** Pending coordination needs a new owner when a worker retires.
- **Origin.** The user selected option B on 12 Dec 2026.
- **Pinned by.** `TestWorkerRetirementForwardsPendingMessagesAndWakesRetirer` and `TestWorkerRetirementForwardsControllerNoticeToProjectCoordinator`.

## B23 Claude.ai routine wakes coalesce per worker

- **Rule.** Routine workers get one automatic wake for a burst, with a configurable minimum interval per worker. Events arriving during the hold join the next wake. [Worker wakes](worker-wake.md#routine-wake-interval) owns the contract.
- **Why.** Each routine wake can spend a Claude turn.
- **Origin.** The user, 12 Dec 2026.
- **Pinned by.** `TestRoutineWakeCoalescesAndUsesLiveInterval` and `TestRoutineWakeFailureKeepsCursor` in `tools/wake/notifier_test.go`.

## B26 Worker chats start in the project's main checkout

- **Rule:** [worker spawn and manual launch](worker-wake.md#spawn-a-worker) open Codex and Claude Code in the host's configured main checkout for that project. The spawned worker creates its own worktree from there when editing the repository.
- **Why:** the Codex app groups chats by their launch directory, and workers still need isolated edits.
- **Origin:** the user, 13 Dec 2026.
- **Pinned by:** `tools/wake/worker_spawn_test.go`: `TestWorkerLaunchHostDelivery`; `internal/jobs/worker_spawn_test.go`: `TestWorkerSpawnProvisionClaimAndReplay`.

## B27 Inbox reminders use the worker's existing wake

- **Rule.** Remind the worker about pending inbox messages on the existing schedule. Coalesce reminder and arrival attention into one wake and build the digest at delivery. The acting worker’s CLI and MCP inbox lists start with the same pending summary line. [Worker wakes](worker-wake.md#wake-rule) owns the wake contract.
- **Pinned by.** `TestInboxReminderCoalescesAndStopsOnAcknowledgment`, `TestWakeDigestUsesCurrentPendingInboxAndGroupsNotices`, `TestRemoteConnectorEvents` and `TestPendingInboxDefaultsFindUnhandledBehindHandledHistory`.

## B32 The coordinator feed covers watched-branch CI and verified queued merges

- **Rule.** The project coordinator receives red and changed watched-branch CI and verified queued merges into watched branches when the [coordinator feed](project-roles.md#coordinator-feed) is enabled. Quiet delivers merges to the inbox without starting or re-arming a wake; a red watched branch still wakes the coordinator. Existing recipients take precedence for the same event.
- **Pinned by.** `TestWatchedBranchCIAlertsOperators`, `TestCoordinatorMergeUsesVerifiedBaseAndPreservesExistingDelivery`, `TestQuietCoordinatorFeedIsReadableWithoutWakeDebtAndDoesNotHideUrgentTraffic`, `TestHostWakeAttention` and `TestRemoteConnectorEvents`.

## B40 Senders hear when a worker is asleep

- **Rule:** giving a job or message to a paused worker is accepted, never refused. The receipt says the worker is paused and why, and suggests another worker for a job. A worker that nothing can wake gets a similar notice. A person who asks a question from a page is told the same about the project's coordinator. Only clients that ask for the notice get it, because older ones would take the unknown field for a failed send and send again. When an active job stops moving on a paused worker, the project's coordinator is told instead of that worker.
- **Why:** a job given to a paused worker sat untouched because nothing told the sender.
- **Origin:** the user, 22 Dec 2026.
- **Pinned by:** `internal/jobs/worker_pause_test.go`: `TestJobReceiptTellsSenderAboutUnreachableWorker`; `internal/inbox/roles_test.go`: `TestRolesRouteMessagesAndSurviveRetirement`; `internal/instancehealth/job_attention_test.go`: `TestQuietJobOnPausedWorkerReachesCoordinator`.

## B42 Agents log mistakes in one line and the coordinator reviews them

- **Rule.** An agent logs a mistake, surprise, confusion or annoyance as one note with phase `friction` and carries on. FireController itself reminds the project coordinator to review the open entries, weekly by default and configurable, with an inbox message that wakes nobody. See the [mistakes log](notes.md#mistakes-log).
- **Origin.** The user, 22 Dec 2026, as a four-week trial that ends if nothing useful comes in.
- **Pinned by.** `TestFrictionReviewReminder`.

## B43 Pausing asks a working chat to finish up

- **Rule:** when a worker is paused, a chat that is working gets one message saying FireController is asking it to pause: finish up and stop. The message is the same for every provider and nothing is stopped by force. A sleeping chat is not woken for it. Later messages wait, and wake the worker after it is resumed ([details](worker-pause.md#what-the-paused-worker-is-told)).
- **Why:** pausing only stopped new wake-ups, so a chat in the middle of a task carried on and used credits without knowing.
- **Origin:** the user, 23 Dec 2026.
- **Pinned by:** `tools/wake/pause_message_test.go`: `TestAskToPauseTellsAWorkingChatOnce`, `TestDeliverIfWorkingNeverStartsAChat`; `internal/jobs/host_wake_test.go`: `TestPauseAndResumeReachTheWakeFeed`.

## B45 A worker can sleep while a command runs

- **Rule.** A worker that only waits for a long command on its machine can [record that wait and end its turn](job-state.md#sleeping-while-a-command-runs). It is woken when the command ends, however it ends, and at the wait's time limit when nothing is known. The job shows what it waits for and until when. FireController doesn't know the command runner, and the runner gets no login. CI, reviews and other jobs keep their own waits.
- **Origin.** The user, 23 Dec 2026 ("I think that change sounds good"). The time limit and looking commands up through the wake helper were our choices.
- **Pinned by.** `internal/jobs/command_waits_test.go`; `tools/wake/commands_test.go`.

## B46 Reports clear on read and questions stay open until resolved

- **Rule.** A [worker report](local-api.md#durable-messages) leaves the pending inbox when the bound recipient with project write access opens its full message or conversation page, marks it seen, or acknowledges it. A preview, a sender read, or a read-only credential does not clear it. Questions remain pending until the recipient answers in the thread or closes them as obsolete with a reason. Bulk receipt operations skip open questions. The inbox and wake summaries count open questions separately.
- **Origin.** The user, 13 Dec 2026.
- **Pinned by.** `TestMessageKindLifecycle` and `TestMCPMessageKindRoundTrip`.

## B48 Typed job waits and missing work

- **Rule.** Typed blockers clear by identity. The last clear makes actionable work ready and sends one durable inbox notice. [Parked jobs](job-state.md#parked-jobs) stay parked and get a grouped reminder. Ideas stay quiet. Overdue launch receipts and quiet jobs use owned notices and the separate stuck-work display. A [confirmed usage hold](job-state.md#when-usage-runs-out) pauses quiet and blocker notices for the affected job.
- **Origin.** The user, 13 Dec 2026.
- **Pinned by.** `TestJobBlockersBlockAndReleaseOnCompletion`, `TestPullBlockersFollowVerifiedPRFacts`, `TestWaitForJobChangeCannotMissOrStealCompletion`, `TestParkedWaitsGroupOnceAndStayParked`, `TestParkedUsageNeedsFreshRecovery`, `TestJobUsageDefersOpeningUntilRecovery` and `TestJobQuietAndLaunchAttention`.

## B49 Chat lifecycle notices go to the project coordinator

- **Rule.** When a retiring or restoring worker has a wake location outside the host helper's chat archive support, FireController [notifies the active project coordinator](worker-retirement.md#chat-lifecycle-notice) with the exact wake kind and target. A worker never receives this notice about its own transition.
- **Pinned by.** `TestWorkerChatLifecycleNotifiesCoordinator`.

## B50 Retiring a worker archives its local Codex chat

- **Rule.** The [host helper](worker-retirement.md#host-chat-archive) archives the retired worker's local Codex chat with a host-wake claim once active workers no longer claim it. Restoring the worker unarchives the chat if the helper archived it and the wake claim still matches.
- **Origin.** The user, 13 Dec 2026.
- **Pinned by.** `TestCodexRetirementAndRestoreAcrossPolls`.

## B121 Temporary workers retire when idle

- **Rule.** Creating or spawning a worker requires an explicit temporary or permanent type. Temporary workers retire and their eligible local Codex chats archive after the project's idle period without an open job. The [retirement policy](worker-retirement.md#temporary-and-permanent-workers) defines the guards, forwarding and restore clock.
- **Origin.** The user, 2 Jan 2027.
- **Pinned by.** `TestWorkerTypeRequiredAndManaged`, `TestWorkerLifecycleReadNegotiation`, `TestAutomaticRetirementWaitsForLaunchConfirmation`, `TestAutomaticRetirementGuards`, `TestTemporaryWorkerClockFollowsJobAssignmentAndCompletion`, `TestAutomaticRetirementForwardsWorkAndRestartsClockOnRestore` and `TestAutomaticRetirementRequiresIdleCodexTurn`.

## B65 Spawning a worker always names its model and effort

- **Rule.** Every request that starts a new worker chat names the model and the effort, for Codex and Claude Code alike: the API, MCP `worker_spawn`, `workers spawn` and the wake helper's manual launch. A request without either is refused with a message asking for it. There is no default, and both go to the runtime as given; `not_applicable` is the explicit effort for a model without effort levels. When Codex opens the chat with other settings, no task is sent and the launch fails.
- **Origin.** The user, 22 Dec 2026 (a worker meant for a cheap model opened on the host's more expensive default).
- **Pinned by.** `internal/jobs/worker_spawn_test.go`: `TestWorkerSpawnProvisionClaimAndReplay`, `TestWorkerLaunchReportsStartedSettings`; `internal/mcpadapter/multiproject_remote_http_test.go`: `TestRemoteWorkerSpawnAdvertisedFields`; `internal/cli/project_owner_test.go`: `TestProjectOwnerCLIExistingOperationsAndPrivateCredentialHash`; `tools/wake/verified_launch_test.go`: `TestLaunchRefusesMissingSettings`, `TestCodexLaunchStopsOnOtherSettings`.

## B66 A wrong wake address doesn't cut a worker off

- **Rule.** When a worker claims a chat that does not exist on its machine, its wakes keep going to the last chat that worked and its coordinator is told once. Persistent wake failures raise one health issue, whichever login follows the worker, and the next wake that gets through clears it. [Worker wakes](worker-wake.md#wake-rule) owns the details.
- **Origin.** The user, 23 Dec 2026 (a worker mistyped its chat ID while claiming again and went quiet with no alert).
- **Pinned by.** `tools/wake/last_chat_test.go`; `internal/jobs/wake_location_missing_test.go`: `TestMissingWakeChatTellsTheCoordinatorOncePerClaim`; `internal/cli/project_lifecycle_host_wake_test.go`: `TestWakeClaimReadsTheChatItRunsIn`.

## B71 Every person and every agent has their own inbox

- **Rule.** A person's [inbox](job-questions.md#people-and-their-inboxes) is there when they sign in, with nothing to claim or set up. Their profile is made the first time they do something in their own name, so a login that agents use to look at pages never becomes a person. The inbox asks once what to call them, and a login's label is never their name. A person can always change their own name and answer their own questions, whatever worker is selected and without permission to manage the project. A question goes to the person the agent names, otherwise to whoever asked for the job, otherwise to everyone on the project. The first person to answer keeps it. It is never handed to somebody else by itself when its person loses access, not even a new one about work they asked for: the agent is told each time.
- **Origin.** The user, 23 Dec 2026 ("inboxes are attached to an entity. They could be a human user or agent worker"; approved the plan the same day). It replaces one named person per project, who had to press "Send questions to me". Everyone getting a question when nobody is named, and two logins being two people, were our choices, shown in the approved plan. The user, 24 Dec 2026: the name rules, and that agents' logins are not people. Making the profile at the first action instead of at sign-in was our choice.
- **Pinned by.** `internal/jobs/people_test.go`; `cmd/fcd/migrate_test.go` for profiles made before; `webapp/src/job-questions.test.tsx`: `shows the name agents see, with nothing to set up first`, `asks once what to call someone, and never shows the name they started with`; `webapp/src/job-questions-api.test.ts`.

## B72 A message from a job page goes to the agent that has the job

- **Rule.** [Message the agent](page-questions.md) on a job page goes to whoever has the job, wakes them, and says beforehand who gets it and who can see it. An unanswered message moves with the job, and waits when nobody has it. The reply shows on the job page and as unread in the sender's inbox until they mark it as read or write back. A conversation belongs to the person who started it. A PR page still goes to the coordinator.
- **Origin.** The user, 23 Dec 2026 (approved the plan). Sending a message about a finished job without an agent to the coordinator, and the "Mark as read" button, were our choices.
- **Pinned by.** `internal/jobs/page_message_test.go`; `webapp/src/page-questions.test.tsx`; `webapp/src/job-questions.test.tsx`: `lists a new reply under its job, with a way to answer and a way to clear it`.

## B74 A person's inbox starts with their questions

- **Rule.** The project banner with the review queue is folded into one bar on a person's own inbox, so the first question shows without scrolling. A tap opens it. Every other page keeps it open.
- **Origin.** The user, 24 Dec 2026.
- **Pinned by.** `webapp/src/project-views.test.tsx`: `folds the banner only on the person's own inbox, one tap from open`.

## B75 An answer is confirmed where the question was

- **Rule.** After an answer, a confirmation takes the question's place, with the question, the answer and who got it, until the user leaves the page. The page doesn't jump. A tapped notification puts its question at the top of the screen, just below the page's header, also when it has been answered since. See [where it shows](job-questions.md#where-it-shows).
- **Origin.** The user, 24 Dec 2026 (the old "Sent to" line was barely noticeable).
- **Pinned by.** `webapp/src/job-questions.test.tsx`: `confirms an answer where the question was, until the agent asks again`; `internal/jobs/question_push_test.go` for the address a notification opens. Where the page scrolls is checked in the demo with a browser.

## B77 People only read a worker's inbox

- **Rule.** On the website, a worker's inbox shows whether each message is unread, seen or acknowledged, with no button to change that. Only the worker clears its messages, through its own tools, so nobody makes it miss one.
- **Origin.** The user, 24 Dec 2026 (approved removing "Mark seen" and "Acknowledge").
- **Pinned by.** `webapp/src/worker-page.test.tsx`: `shows questions, then messages, then what was handled, and nothing that clears them`.

## B78 An agent's login works only as that agent

- **Rule.** A new login that can read and write names the one worker it acts as. Acting as every worker has to be asked for (`any_worker`). Giving a read-only login write needs the same choice, and so does adding a login that names no worker to another project with write. Logins for people (read-only or manage), shared plugin sign-ins and logins that already exist are unchanged.
- **Origin.** The user, 23 Dec 2026, after a setup trial where one agent could send messages as another.
- **Pinned by.** `internal/server/login_worker_test.go`: `TestReadWriteLoginNeedsItsWorkerNamed`, `TestGivingAReaderWriteNeedsItsWorkerNamed`, `TestAddingALoginWithWriteNeedsEveryWorkerSaid`.

## B79 Agents' questions go to the user's own inbox

- **Rule.** People are users and agents are workers, kept apart. An agent asks the user a [question on a job](job-questions.md), holding one named step or the whole job, and carries on with the rest. The website's inbox opens on the user's own questions, not on a worker. Only the signed-in user can answer. Picking an option settles the question; a typed answer waits for the agent to accept it, ask again or withdraw. The answer wakes the job's assignee once, and is kept for the next assignee when there is none. [Every answer](job-questions.md#every-answer-in-one-place) can be listed with what was asked and recommended, by agents across the project and by a person for their own.
- **Origin.** The user, 23 Dec 2026.
- **Pinned by.** `internal/jobs/questions_test.go`; `internal/jobs/question_history_test.go`; `webapp/src/job-questions.test.tsx` (the inbox, the number on its tab and who can answer).

## B82 A new question or reply can reach the user's phone

- **Rule.** A user can turn on [notifications on a phone](job-questions.md#on-a-phone). The choices are a notification with a sound, one without, or off, with the current one marked. Each new question notifies once. So does an agent's reply to a message the user sent, but several close together in one conversation make one notification. The app's icon shows how many questions need an answer; replies don't count. One icon covers every project. Follow-ups, reminders, automatic notices and messages between agents don't notify.
- **Origin.** The user, 23 Dec 2026 (wanted the red number on the app's icon); 24 Dec 2026 (asked for a clear choice); 25 Dec 2026 (wanted replies to notify too, because they were easy to miss). The number without a notification is not offered, because Apple shows every notification.
- **Pinned by.** `internal/jobs/question_push_test.go`; `webapp/src/phone-notifications.test.tsx`.

## B83 One question sets a project up, and nothing changes until it is saved

- **Rule.** Settings opens on ["How do you want to work?"](work-styles.md): Jobs and messages only, Simple PRs, Stacked PRs or Develop first, with how much review as a separate choice. It can suggest one from the repository, shows every setting it would change, crosses out what the project has now, and gives the lines for `AGENTS.md`. Agents ask the same question during setup. A project keeps its settings until someone saves.
- **Origin.** The user, 23 Dec 2026 (approved the mockup: "it looks fantastic"). Setting reviews up on a new project, asking for a worker when automatic reviews turn on, and the number boxes for rounds were our additions.
- **Pinned by.** `internal/workstyle/workstyle_test.go`; `webapp/src/work-style.test.tsx`.

## B96 A job can need a check before it finishes

- **Rule.** A job says when it is done, and at the end what was delivered and how it was checked. Changes to "Done when" stay visible. With the optional [check](job-finish.md#the-check) on, the job finishes only when a check, recorded separately after the result, says it matches. The chat that built it must not check it. FireController can't tell chats of one worker apart, so it says when the worker that built it also checked it. Any agent can switch the check off with a reason, which stays in the history. Without the check, a job finishes in one edit. A job that is dropped needs no check.
- **Origin.** The user, 23 Dec 2026 (approved the optional check). How it works when chats share a worker was our choice.
- **Pinned by.** `internal/jobs/finish_test.go`: `TestJobResultAndDoneWhen`, `TestJobNeedsACheckBeforeItFinishes`, `TestCheckByTheSameWorkerSaysSo`, `TestSwitchingACheckOffNeedsAReason`; `webapp/src/job-finish.test.tsx`.

## B97 A job closes as done or dropped

- **Rule.** Closing a job says which it was. **Done** needs what was delivered and a pick for [What changed](job-summaries.md#big-small-or-nothing): big (shown in full), small (a one-liner folded under Smaller changes for its day) or nothing to see. **Dropped** needs a reason from a list (redundant, replaced by another job, not worth it, no longer needed, other), and only "other" needs words. A dropped job never shows on What changed. The coordinator can move a pick later. Jobs closed before this stay as they were.
- **Why.** What changed should fill itself as jobs close, without a separate task to curate it.
- **Origin.** The user, 24 Dec 2026 ("if its a requiremnt onclsure for work properly completed not closed as redundant etc we could require it and have a flag for importance?" and, on dropped, "idk if want some preset options as alernative to text reason required"). Asking for the pick when the result of a job that needs a check is recorded, and telling jobs that waited for a dropped one, were our choices.
- **Pinned by.** `internal/jobs/closing_test.go`; `webapp/src/changes-page.test.tsx`: `folds the small changes of a day away`; `webapp/src/job-finish.test.tsx`: `says why a job was dropped instead of showing an empty result`.

## B98 Approved work can't be parked and forgotten

- **Rule.** Every unfinished job shows [whether anyone is working on it](job-state.md#who-is-working-on-it) and when it last moved, from FireController's own records. When the user has approved work on a job and nobody is doing it, the project coordinator is told and reminded, also when an agent parked or paused the job. The reminder clock resumes when the worker’s usage hold ends. A job can't finish with approved work left. When the user says "not now", the approval is taken back, so work they parked on purpose raises no alert.
- **Origin.** The user, 23 Dec 2026 (asked why approved work was not being done). Telling the coordinator and the separate `approved_work` line were our choices.
- **Pinned by.** `internal/jobs/finish_test.go`: `TestJobSaysWhetherAnyoneIsWorkingOnIt`; `internal/instancehealth/job_attention_test.go`: `TestApprovedWorkNobodyIsDoingReachesCoordinator`; `webapp/src/job-work.test.tsx`.

## B99 A job is quiet after four hours

- **Rule.** An active job without a wait counts as [quiet](job-state.md#quiet-work) after four hours without progress, unless the project or the job sets another time. Reminders continue until it moves. Time on a confirmed usage hold for the assignee or a worker named by a blocker counts toward neither the quiet threshold nor reminder or answer intervals.
- **Origin.** The agreed jobs page, 23 Dec 2026. It was two hours before.
- **Pinned by.** `internal/instancehealth/job_attention_test.go`: `TestQuietAgentIsRecordedInTheJobHistory`. `internal/instancehealth/job_usage_test.go` covers `TestJobUsagePausesClocksAndKeepsExistingNotices`.

## B100 Everything that happens on a job is in one history

- **Rule.** Updates, questions and answers, state, assignee, waits, "Done when", the result, the check, and an agent that went quiet, couldn't be reached or didn't answer are [one list on the job](job-history.md), newest first.
- **Origin.** The user, 23 Dec 2026 (asked for the agreed jobs page to be built).
- **Pinned by.** `internal/jobs/log_test.go`: `TestJobHistoryIsOneList`; `internal/instancehealth/job_attention_test.go`: `TestQuietAgentIsRecordedInTheJobHistory`; `webapp/src/job-history.test.tsx`.

## B110 Codex wakes wait while Codex is out of usage

- **Rule.** Before a Codex wake the helper reads the account's usage. Once the plan's usage is used up, Codex wakes wait, even when credits are left, unless `codex_spend_credits` is on. Coordinators outside Codex are told once that Codex is out, when it is back and that messages wait, and once when it is back. When it is back, the three chats that waited longest are woken, then one more every two minutes. Coordinators are told once a week when 15% is left. Usage that can't be read changes nothing, and a wake whose turn fails for lack of usage counts as not delivered. See [worker wakes](worker-wake.md#when-codex-is-out-of-usage).
- **Origin.** The coordinator for the user, 27 Dec 2026, after 691 credits went in a few minutes once the weekly allowance ran out and wakes kept failing; it agreed the plan and set its points. The minute between readings, 15 minutes while held and the order of release were our choices.
- **Pinned by.** `tools/wake/usage_test.go`.
