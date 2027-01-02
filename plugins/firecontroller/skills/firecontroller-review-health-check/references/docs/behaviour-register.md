# Behaviour register

These are the user’s decisions. [Ask the user](job-questions.md) before changing one or weakening or removing anything a protected test checks.

You can edit a protected test if it still checks everything it checked before. For example, you can follow a moved file, update a label in a test or make an assertion stricter. Record what changed and why on the job. Add tests for new decisions. See [design decisions](decisions.md) for architecture.

## How to add an entry

Keep one short entry per decided behaviour. Give it the next number after the highest current one, add a link below and record the rule, why it matters, its origin and the test that protects it. Mark missing coverage as a gap and explain what it leaves untested. Avoid a large test just to fill that field. Keep mechanics in the design document and link to it. Only retire an entry with the user’s OK and name the commit that replaced it.

## Ideas the user turned down

Don't build or suggest these again unless the user raises them or important new facts change the answer.

- Review rounds that cover only the fixes or only the changed lines (12 Dec 2026). The user wants full rounds.
- A delay or quiet period before `develop` CI starts after a push (Dec 2026).
- Before v1, support for old versions beyond what our own setup needs (12 Dec 2026). Reject review findings that ask for it.
- One switch that holds every wake and phone alert for a while (built 22 Dec, removed 23 Dec 2026). [Pausing a worker](worker-pause.md) stays.

## Reviews and queue

- [B01 Hosted reply wait backs off, then re-asks once](behaviour-reviews.md#b01-hosted-reply-wait-backs-off-then-re-asks-once)
- [B02 Blocked work reminds its owner: at once, 1 hour, then every 4 hours](behaviour-reviews.md#b02-blocked-work-reminds-its-owner-at-once-1-hour-then-every-4-hours)
- [B04 A stack is a queue; the merge gate judges only its front PR](behaviour-reviews.md#b04-a-stack-is-a-queue-the-merge-gate-judges-only-its-front-pr)
- [B06 "More" review rounds count beyond pending work](behaviour-reviews.md#b06-more-review-rounds-count-beyond-pending-work)
- [B07 Every unfinished review attempt keeps a pill](behaviour-reviews.md#b07-every-unfinished-review-attempt-keeps-a-pill)
- [B08 An unreadable CodeRabbit review is shown raw, never read by AI](behaviour-reviews.md#b08-an-unreadable-coderabbit-review-is-shown-raw-never-read-by-ai)
- [B10 Auto-restack is off by default and silent on success](behaviour-reviews.md#b10-auto-restack-is-off-by-default-and-silent-on-success)
- [B11 A stale review request is replaced or reported, never silently rebound](behaviour-reviews.md#b11-a-stale-review-request-is-replaced-or-reported-never-silently-rebound)
- [B14 Hosted dispatch is serial until CodeRabbit confirms the run, then moves on](behaviour-reviews.md#b14-hosted-dispatch-is-serial-until-coderabbit-confirms-the-run-then-moves-on)
- [B16 Full race runs on the front of each stack, protected PRs and every push](behaviour-reviews.md#b16-full-race-runs-on-the-front-of-each-stack-protected-prs-and-every-push)
- [B17 A proven-ended CLI attempt releases its PR when its capture cannot be decoded](behaviour-reviews.md#b17-a-proven-ended-cli-attempt-releases-its-pr-when-its-capture-cannot-be-decoded)
- [B18 Oversized PRs hold before a review attempt](behaviour-reviews.md#b18-oversized-prs-hold-before-a-review-attempt)
- [B24 Review dispatch holds stop new provider work](behaviour-reviews.md#b24-review-dispatch-holds-stop-new-provider-work)
- [B29 The merge gate explains review holds](behaviour-reviews.md#b29-the-merge-gate-explains-review-holds)
- [B30 The merge gate uses retained review lane completion](behaviour-reviews.md#b30-the-merge-gate-uses-retained-review-lane-completion)
- [B31 The merge gate checks review lanes and native CI](behaviour-reviews.md#b31-the-merge-gate-checks-review-lanes-and-native-ci)
- [B35 Routing a finding out of a PR releases that PR's merge gate](behaviour-reviews.md#b35-routing-a-finding-out-of-a-pr-releases-that-prs-merge-gate)
- [B37 PRs queued by their author wait for nobody until reviews open](behaviour-reviews.md#b37-prs-queued-by-their-author-wait-for-nobody-until-reviews-open)
- [B41 Queue order decides the next review slot](behaviour-reviews.md#b41-queue-order-decides-the-next-review-slot)
- [B51 Pending review results lead the lane status box](behaviour-reviews.md#b51-pending-review-results-lead-the-lane-status-box)
- [B53 The queue merge control follows GitHub state, and auto-merge can be set early](behaviour-reviews.md#b53-the-queue-merge-control-follows-github-state-and-auto-merge-can-be-set-early)
- [B54 A Merge press waits out the merge gate's recheck](behaviour-reviews.md#b54-a-merge-press-waits-out-the-merge-gates-recheck)
- [B55 A running Hosted review survives source movement](behaviour-reviews.md#b55-a-running-hosted-review-survives-source-movement)
- [B58 Routed findings reach the receiving PR's worker](behaviour-reviews.md#b58-routed-findings-reach-the-receiving-prs-worker)
- [B64 Single PRs sit above every stack without Priority](behaviour-reviews.md#b64-single-prs-sit-above-every-stack-without-priority)
- [B67 Findings have three severities](behaviour-reviews.md#b67-findings-have-three-severities)
- [B68 Review rounds are scored major 5, minor 2, trivial 1](behaviour-reviews.md#b68-review-rounds-are-scored-major-5-minor-2-trivial-1)
- [B69 "Levelled off" is advice only](behaviour-reviews.md#b69-levelled-off-is-advice-only)
- [B70 Findings are listed by severity, then decision](behaviour-reviews.md#b70-findings-are-listed-by-severity-then-decision)
- [B87 Rejected, deferred and routed each mean one thing](behaviour-reviews.md#b87-rejected-deferred-and-routed-each-mean-one-thing)
- [B91 New findings block a merge through the merge gate, not by turning auto-merge off](behaviour-reviews.md#b91-new-findings-block-a-merge-through-the-merge-gate-not-by-turning-auto-merge-off)
- [B93 A PR out of line in its stack messages its owner once](behaviour-reviews.md#b93-a-pr-out-of-line-in-its-stack-messages-its-owner-once)
- [B94 The merge gate can pass a PR on GitHub's test merge against an earlier base](behaviour-reviews.md#b94-the-merge-gate-can-pass-a-pr-on-githubs-test-merge-against-an-earlier-base)
- [B102 A stuck review reaches the coordinator once](behaviour-reviews.md#b102-a-stuck-review-reaches-the-coordinator-once)
- [B104 A review lost to a push or base change is asked for again](behaviour-reviews.md#b104-a-review-lost-to-a-push-or-base-change-is-asked-for-again)
- [B108 Every PR waiting for a review shows its place, then what it waits for](behaviour-reviews.md#b108-every-pr-waiting-for-a-review-shows-its-place-then-what-it-waits-for)
- [B109 A place in the queue counts as the next review](behaviour-reviews.md#b109-a-place-in-the-queue-counts-as-the-next-review)
- [B113 Open subagent findings hold the merge](behaviour-reviews.md#b113-open-subagent-findings-hold-the-merge)
- [B114 Correct finding severity during adjudication](behaviour-reviews.md#b114-correct-finding-severity-during-adjudication)
- [B120 Agents change everyday review settings themselves](behaviour-reviews.md#b120-agents-change-everyday-review-settings-themselves)

## Jobs and messages

- [B12 Wakes are on for every worker, with no manager step](behaviour-jobs.md#b12-wakes-are-on-for-every-worker-with-no-manager-step)
- [B13 Watched branches are picked at project setup, never derived](behaviour-jobs.md#b13-watched-branches-are-picked-at-project-setup-never-derived)
- [B15 One request provisions a worker and queues its chat](behaviour-jobs.md#b15-one-request-provisions-a-worker-and-queues-its-chat)
- [B19 A person-facing job blocker alerts the job creator](behaviour-jobs.md#b19-a-person-facing-job-blocker-alerts-the-job-creator)
- [B21 Retiring a worker hands pending messages to the retirer](behaviour-jobs.md#b21-retiring-a-worker-hands-pending-messages-to-the-retirer)
- [B23 Claude.ai routine wakes coalesce per worker](behaviour-jobs.md#b23-claudeai-routine-wakes-coalesce-per-worker)
- [B26 Worker chats start in the project's main checkout](behaviour-jobs.md#b26-worker-chats-start-in-the-projects-main-checkout)
- [B27 Inbox reminders use the worker's existing wake](behaviour-jobs.md#b27-inbox-reminders-use-the-workers-existing-wake)
- [B32 The coordinator feed covers watched-branch CI and verified queued merges](behaviour-jobs.md#b32-the-coordinator-feed-covers-watched-branch-ci-and-verified-queued-merges)
- [B40 Senders hear when a worker is asleep](behaviour-jobs.md#b40-senders-hear-when-a-worker-is-asleep)
- [B42 Agents log mistakes in one line and the coordinator reviews them](behaviour-jobs.md#b42-agents-log-mistakes-in-one-line-and-the-coordinator-reviews-them)
- [B43 Pausing asks a working chat to finish up](behaviour-jobs.md#b43-pausing-asks-a-working-chat-to-finish-up)
- [B45 A worker can sleep while a command runs](behaviour-jobs.md#b45-a-worker-can-sleep-while-a-command-runs)
- [B46 Reports clear on read and questions stay open until resolved](behaviour-jobs.md#b46-reports-clear-on-read-and-questions-stay-open-until-resolved)
- [B48 Typed job waits and missing work](behaviour-jobs.md#b48-typed-job-waits-and-missing-work)
- [B49 Chat lifecycle notices go to the project coordinator](behaviour-jobs.md#b49-chat-lifecycle-notices-go-to-the-project-coordinator)
- [B50 Retiring a worker archives its local Codex chat](behaviour-jobs.md#b50-retiring-a-worker-archives-its-local-codex-chat)
- [B121 Temporary workers retire when idle](behaviour-jobs.md#b121-temporary-workers-retire-when-idle)
- [B65 Spawning a worker always names its model and effort](behaviour-jobs.md#b65-spawning-a-worker-always-names-its-model-and-effort)
- [B66 A wrong wake address doesn't cut a worker off](behaviour-jobs.md#b66-a-wrong-wake-address-doesnt-cut-a-worker-off)
- [B71 Every person and every agent has their own inbox](behaviour-jobs.md#b71-every-person-and-every-agent-has-their-own-inbox)
- [B72 A message from a job page goes to the agent that has the job](behaviour-jobs.md#b72-a-message-from-a-job-page-goes-to-the-agent-that-has-the-job)
- [B74 A person's inbox starts with their questions](behaviour-jobs.md#b74-a-persons-inbox-starts-with-their-questions)
- [B75 An answer is confirmed where the question was](behaviour-jobs.md#b75-an-answer-is-confirmed-where-the-question-was)
- [B77 People only read a worker's inbox](behaviour-jobs.md#b77-people-only-read-a-workers-inbox)
- [B78 An agent's login works only as that agent](behaviour-jobs.md#b78-an-agents-login-works-only-as-that-agent)
- [B79 Agents' questions go to the user's own inbox](behaviour-jobs.md#b79-agents-questions-go-to-the-users-own-inbox)
- [B82 A new question or reply can reach the user's phone](behaviour-jobs.md#b82-a-new-question-or-reply-can-reach-the-users-phone)
- [B83 One question sets a project up, and nothing changes until it is saved](behaviour-jobs.md#b83-one-question-sets-a-project-up-and-nothing-changes-until-it-is-saved)
- [B96 A job can need a check before it finishes](behaviour-jobs.md#b96-a-job-can-need-a-check-before-it-finishes)
- [B97 A job closes as done or dropped](behaviour-jobs.md#b97-a-job-closes-as-done-or-dropped)
- [B98 Approved work can't be parked and forgotten](behaviour-jobs.md#b98-approved-work-cant-be-parked-and-forgotten)
- [B99 A job is quiet after four hours](behaviour-jobs.md#b99-a-job-is-quiet-after-four-hours)
- [B100 Everything that happens on a job is in one history](behaviour-jobs.md#b100-everything-that-happens-on-a-job-is-in-one-history)
- [B110 Codex wakes wait while Codex is out of usage](behaviour-jobs.md#b110-codex-wakes-wait-while-codex-is-out-of-usage)

## Website

- [B03 The health banner shows real faults only](behaviour-website.md#b03-the-health-banner-shows-real-faults-only)
- [B05 GUI times are relative](behaviour-website.md#b05-gui-times-are-relative)
- [B20 Health has its own tab](behaviour-website.md#b20-health-has-its-own-tab)
- [B25 Optional review facts sit below the desktop slots](behaviour-website.md#b25-optional-review-facts-sit-below-the-desktop-slots)
- [B44 Every row of the desktop review queue starts with a status](behaviour-website.md#b44-every-row-of-the-desktop-review-queue-starts-with-a-status)
- [B52 Back from PR review history resumes the queue's reading position](behaviour-website.md#b52-back-from-pr-review-history-resumes-the-queues-reading-position)
- [B56 The CI pill uses one required-check window](behaviour-website.md#b56-the-ci-pill-uses-one-required-check-window)
- [B57 Delivery and Review queue have separate tabs](behaviour-website.md#b57-delivery-and-review-queue-have-separate-tabs)
- [B119 Delivery puts questions and blocked jobs first](behaviour-website.md#b119-delivery-puts-questions-and-blocked-jobs-first)
- [B59 Queue rows keep their height on phones](behaviour-website.md#b59-queue-rows-keep-their-height-on-phones)
- [B60 A queue row and its side panel are one colour](behaviour-website.md#b60-a-queue-row-and-its-side-panel-are-one-colour)
- [B61 Sign in opens over the page](behaviour-website.md#b61-sign-in-opens-over-the-page)
- [B62 Edit popups open as a centered dialog](behaviour-website.md#b62-edit-popups-open-as-a-centered-dialog)
- [B63 Pictures and agents' pages open in the same popup](behaviour-website.md#b63-pictures-and-agents-pages-open-in-the-same-popup)
- [B73 Every part of an inbox card is its own zone](behaviour-website.md#b73-every-part-of-an-inbox-card-is-its-own-zone)
- [B76 Every worker has a page, and switching is quick](behaviour-website.md#b76-every-worker-has-a-page-and-switching-is-quick)
- [B84 Agents can look at any page](behaviour-website.md#b84-agents-can-look-at-any-page)
- [B85 The website's pages stay plain](behaviour-website.md#b85-the-websites-pages-stay-plain)
- [B86 A phone's tabs are a bar at the bottom](behaviour-website.md#b86-a-phones-tabs-are-a-bar-at-the-bottom)
- [B88 A review's own page is one short card, then its findings](behaviour-website.md#b88-a-reviews-own-page-is-one-short-card-then-its-findings)
- [B89 PR titles open our page, and only the GitHub link opens GitHub](behaviour-website.md#b89-pr-titles-open-our-page-and-only-the-github-link-opens-github)
- [B92 A PR that isn't based on the one before it shows its base in red](behaviour-website.md#b92-a-pr-that-isnt-based-on-the-one-before-it-shows-its-base-in-red)
- [B101 Small numbers have − and + buttons](behaviour-website.md#b101-small-numbers-have--and--buttons)
- [B103 The public page is published from Settings and checked monthly](behaviour-website.md#b103-the-public-page-is-published-from-settings-and-checked-monthly)
- [B105 Only Sign out signs other tabs out](behaviour-website.md#b105-only-sign-out-signs-other-tabs-out)
- [B106 Visitors can look round, and never see anything private](behaviour-website.md#b106-visitors-can-look-round-and-never-see-anything-private)
- [B107 The Project page introduces the project](behaviour-website.md#b107-the-project-page-introduces-the-project)
- [B111 Show when a Codex worker is out of usage](behaviour-website.md#b111-show-when-a-codex-worker-is-out-of-usage)
- [B112 Show Claude usage without spending it](behaviour-website.md#b112-show-claude-usage-without-spending-it)
- [B115 Reading position and review updates](behaviour-website.md#b115-reading-position-and-review-updates)
- [B116 The demo distinguishes FireController from Lantern](behaviour-website.md#b116-the-demo-distinguishes-firecontroller-from-lantern)
- [B117 Failed reads and saves share one way to try again](behaviour-website.md#b117-failed-reads-and-saves-share-one-way-to-try-again)
- [B118 Desktop project tabs stay below the header](behaviour-website.md#b118-desktop-project-tabs-stay-below-the-header)

## Deploys and backups

- [B09 Every controller fault carries a plain-lookup triage bundle](behaviour-deploys.md#b09-every-controller-fault-carries-a-plain-lookup-triage-bundle)
- [B22 Restore proof and offsite batch wait for each other](behaviour-deploys.md#b22-restore-proof-and-offsite-batch-wait-for-each-other)
- [B28 Schema changes make a fresh managed backup due at startup](behaviour-deploys.md#b28-schema-changes-make-a-fresh-managed-backup-due-at-startup)
- [B33 Derived-data backfills run online after startup](behaviour-deploys.md#b33-derived-data-backfills-run-online-after-startup)
- [B34 Lock-capable deploys hand over without a gap](behaviour-deploys.md#b34-lock-capable-deploys-hand-over-without-a-gap)
- [B36 The next run settles interrupted recovery work](behaviour-deploys.md#b36-the-next-run-settles-interrupted-recovery-work)
- [B39 Alerts reach someone who can act, once](behaviour-deploys.md#b39-alerts-reach-someone-who-can-act-once)
- [B47 Deploy requests a safe stop for running backups](behaviour-deploys.md#b47-deploy-requests-a-safe-stop-for-running-backups)
- [B80 The phone only gets alerts FireController knows about](behaviour-deploys.md#b80-the-phone-only-gets-alerts-firecontroller-knows-about)
- [B81 The backup key is stored beside the backups](behaviour-deploys.md#b81-the-backup-key-is-stored-beside-the-backups)
- [B90 Coordinators hear about an outage from the PC, once down and once back](behaviour-deploys.md#b90-coordinators-hear-about-an-outage-from-the-pc-once-down-and-once-back)
- [B95 FireController watches the computers agents run on, and never kills anything](behaviour-deploys.md#b95-firecontroller-watches-the-computers-agents-run-on-and-never-kills-anything)
