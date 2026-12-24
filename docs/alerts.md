# Alerts and who gets them

**In short:** every alert and notice FireController sends, who receives it and why. Start with the rules when adding a new one. The table lists what the code does today; planned changes are listed separately below it.

This page owns the routing overview. The full behavior stays with [instance health](instance-health.md) (faults, reminders and phone pushes), [PR inbox notifications](review-notifications.md) (PR notices), [job state](job-state.md) (job waits) and [project roles](project-roles.md) (who holds a role). `TestAlertRegister` fails when the code sends an alert this table does not list, or the table lists one the code no longer sends.

## Lanes

| Lane | Who receives it | What belongs here |
| --- | --- | --- |
| Operations | The instance's operator workers, in the operations home project. People with access also see it in the health banner and Health tab on every project page. | FireController or its host is at fault, or needs access it lacks |
| PR owner | One worker: the `review-queue-owner` role; without one, the worker who last did explicit review work on the PR; without either, the project's `coordinator` | Someone has to act on one PR |
| Requester | The worker who asked for that review | A review they asked for did not run |
| Integrator | The `integrator` role; without one, the PR owner | A PR head conflicts with the shared integration branch |
| Coordinator | The project's `coordinator` role | A shared branch, or project housekeeping |
| Job | The job's creator, launcher or assignee, as the row says; the `coordinator` stands in for a missing creator or launcher | One job needs help or can continue |
| Project page | Nobody is messaged; anyone who can read the project sees the [stuck work](instance-health.md#stuck-work) line | Work nobody owns, or that its owner has ignored |
| Outside monitor | Whoever the external monitor is set to alert | FireController is down and cannot report it itself |

## Rules for a new alert

Rules marked **Decided** are in the [behavior register](behaviour-register.md) or the owning document. Rules marked **Proposed** are not yet agreed.

1. **Decided. Send it to whoever can fix it.** The same test decides which pages show it.
2. **Decided. If FireController itself is at fault, tell operations,** even when the fault shows up on a PR. A PR owner cannot fix the controller.
3. **Decided. If someone has to act on a PR, tell that PR's one owner.** Do not tell every follower.
4. **Decided. When both are true, tell both,** and say in each message what that reader should do.
5. **Decided. A broken shared branch goes to the project's coordinator.** Operations hears only when the project has no coordinator.
6. **Decided. A job waiting on a person goes to the job's creator,** or the coordinator when the creator cannot be told, and never to the worker who recorded the wait.
7. **Decided. Waiting work never becomes an operations alert because of its age.** Its owner is reminded, then it appears as stuck work on the project page.
8. **Decided. Normal waits are silent, except CodeRabbit's chat limit** (`coderabbit_chat_limit`), which the user asked to hear about every time. A review stop counts as a fault unless its reason is on the list of normal waits, so a new reason alerts by default.
9. **Decided. Two things go to a phone:** critical operations alerts go to the operators' phone, and a new [job question](job-questions.md#on-a-phone) goes once to the devices its user turned on.
10. **Decided. While FireController is still retrying by itself, tell nobody,** again except for the chat limit. Alert once when the retries run out, or when a due retry does not run.
11. **Decided. An alert must not disappear because its role is empty.** Tell the next lane up: coordinator, then operations. Waiting work without an owner follows rule 7 and shows on the project page.

## Delivery and repeats

Every inbox message can wake its recipient's chat when that worker has [wake-ups](worker-wake.md) set up. The exceptions are a merge notice when the coordinator feed is in quiet mode, a CI failure without a code change, and a mistakes log reminder. A message left unacknowledged wakes the recipient again after one hour, then every four hours, whatever kind it is. The table uses these names for what the alert itself does:

- **Once:** one message for that event. Nothing new is sent, only the ordinary inbox reminder above.
- **Owner reminders:** a message when it opens, another after one hour, then every four hours until it clears. It is never critical and never goes to the phone.
- **Operator reminders:** a message when it opens, then one a day, at most three. While it is critical it is also pushed to the phone, once a day, with one push when it clears.

The one-hour and four-hour intervals are project settings. A cleared alert leaves the inbox without a further message.

## The alerts

Kinds with underscores are [instance health](instance-health.md#detectors) kinds. Kinds with hyphens are inbox message key prefixes.

| Kind | Sent when | Lane | Repeats | Clears when | Why it goes there |
| --- | --- | --- | --- | --- | --- |
| `backup_local`, `backup_offsite` | A backup failed or is overdue, or its status has been unknown for an hour | Operations | Operator reminders; critical after 24 hours | The backup is healthy | Only an operator can fix the host or storage |
| `restore_proof` | No weekly restore test result, none passed for 8 days, or the last one failed | Operations | Operator reminders; critical at once if it failed | A recent test passes | As above |
| `disk_low` | The data volume is under 25% free | Operations | Operator reminders; critical under 15% | It is back above 25% | As above |
| `memory_high` | Memory is over 85% of its limit for 3 checks | Operations | Operator reminders; never critical | 2 checks at or below it | As above |
| `overload` | CPU at 80% of its limit, or 10 or more requests refused, for 2 checks | Operations | Operator reminders; critical after 1 hour | 2 checks below it | As above |
| `overload` | "GitHub webhooks refused": the server refused a signed GitHub delivery for its size, signature or content | Operations | Operator reminders; never critical | 12 checks, about an hour, without another | GitHub does not send it again, so its PRs wait for the next poll. Only an operator can change the limits or the secret |
| `overload` (GitHub request limit) | GitHub refused the controller for its hourly request limit. CI reads, reviews and the merge gate wait until the reset | Operations | Operator reminders; never critical | GitHub's reset time passes | The login may be shared with agents' gh, so an operator finds the bulk reads |
| `ci_read_failed` | FireController's own reader failed to read a PR's required CI 3 times in a row with the same cause: it refused GitHub's reply, or GitHub refused its access. One alert per cause, whatever the number of PRs. A single failed read that recovers, CI still running, a missing check, GitHub's limits and outages stay quiet | Operations | Operator reminders; critical after 1 hour | No PR has failed that way 3 times in a row within the last hour; a good read of a PR clears it. Just after a restart, open alerts are kept for 15 minutes | The PRs show CI as unverified and the merge gate approves none of them. A PR owner cannot fix the reader |
| `coderabbit_chat_limit` | A CodeRabbit account met its chat limit, which counts comments, not reviews. One alert per account each time, whatever the number of PRs | Operations | Critical at once, so it reaches the phone; operator reminders | The limit passes, at most an hour | The reviews wait in the queue and start again by themselves; the user wants to know when it happens |
| `computer_quiet` | A computer that runs agents sent no [reading](computer-health.md) for 5 minutes without saying it was stopping | Operations. The project's coordinator has `computer-health` | Critical at once, so it reaches the phone; operator reminders | Readings return, the helper stops normally, or 7 days | The coordinator may be on the computer that froze, so the user has to hear too |
| `unclean_restart` | The previous run ended without a clean shutdown | Operations | Operator reminders; critical at 3 in an hour | 24 hours without another | As above |
| `deploy_wait` | A deploy has waited 45 minutes for its turn | Operations | Operator reminders; never critical | The wait ends | As above |
| `wake_failed`, `wake_stuck` | A worker's wakes failed for 10 minutes or can't work without a fix, the server could not wake a hosted chat, or a queued wake was not taken | Operations | Operator reminders; critical after 24 hours, or at once when the worker is itself an operator | A later wake works, or a hosted chat's subscription ends | The helper and its logins live on the host. An operator that cannot be woken will not read its own alert, so the phone carries it |
| `controller_fault` | An agent in any project reports that FireController misbehaved or lacks access | Operations | Operator reminders; critical after 24 hours | The reporter or an operator resolves it | Agents need not know who runs the instance |
| `restack_push_denied` | GitHub refuses the push permission that auto-restack needs (a `controller_fault`) | Operations | As `controller_fault` | An operator resolves it | Only an operator can change the credential |
| `hosted_chat_limit_unparsed`, `hosted_allowance_reply_unsupported` | CodeRabbit's reply about limits has wording FireController cannot read (a `controller_fault`) | Operations | As `controller_fault` | An operator resolves it | The reader needs a code fix |
| `stuck_review_operation` | A review has made no progress for 2 hours, or 1 hour for a posted Hosted review with no confirmed running check | Operations, and the project page | Operator reminders; never critical | It moves or ends | The review engine is stuck, not the PR |
| `stuck_review_operation` | A finished Hosted review could not be imported for 5 minutes, or at once if its request has already ended | Operations, and the project page. The PR owner has `review-capture-attention` | Operator reminders; critical after 3 hours | It is recovered or released | The reader needs a code fix |
| `stuck_review_operation` | A Hosted review was imported on an open PR, but some of its findings could not be read | Operations, and the project page. The PR owner reads it in `review-ready` | Operator reminders; critical after 3 hours | It is released, or the PR closes | The reader needs a code fix. The PR's merge is held meanwhile |
| `stuck_review_operation` | A review stopped on a fault and automatic retries ran out or did not run | Operations and PR owner, and the project page | Operator reminders to operations, never critical; owner reminders to the PR owner | A newer review runs, or the stop is 3 days old | Operations fixes the cause; the owner has to ask for the review again |
| `stuck_review_operation` | Checks of a project's automatic review queue have kept [failing](review-scheduling.md#queue-order-decides-the-next-slot) after their retries, for example because GitHub refuses access | Operations | Operator reminders; never critical | A check works, automatic scheduling is off, the project's reviews are paused or the lane's channel removed, or no queued PR needs a review | No review can start there, and only an operator can repair access or stored data |
| `branch_ci_failed` | A [watched branch](instance-health.md#watched-branch-ci) is red | Coordinator; operations if there is none | Owner reminders; for operations, operator reminders, critical after 1 hour | The branch is green or no longer watched | A red shared branch is the project's work |
| `branch_ci_failed` | A [scheduled workflow](instance-health.md#watched-branch-ci) failed its latest scheduled run on a watched branch | Coordinator; operations if there is none | A message when it opens, then one a day, at most three; for operations, operator reminders | The workflow passes, is disabled or deleted, or its branch is no longer watched | Nobody is waiting on a scheduled run, so its failure is easy to miss |
| `coordinator:branch-red` | The same red branch, or a different set of failures, when the [coordinator feed](project-roles.md#coordinator-feed) is on or quiet | Coordinator. Skipped for an operator in the operations home project | Once per set of failures. It replaces the opening `branch_ci_failed` message | The branch is green or no longer watched | As above |
| `coordinator:queued-merge` | A queued PR merged into a watched branch and the coordinator feed is on | Coordinator, unless already told about this merge. It does not wake them in quiet mode | Once | Acknowledged | News about a shared branch |
| `coordinator:friction-review` | [Mistakes log](notes.md#mistakes-log) entries have been open for the review interval, a week by default. The interval is a project setting and can be turned off | Coordinator; nobody if there is none, and it is sent once there is one. It wakes nobody | Once per interval while entries stay open. A new one replaces the last | Every entry is closed, or the setting is turned off | Project housekeeping that can wait until the coordinator next reads its inbox |
| `auto-enroll-review` | A PR [queued by its author](review-execution.md#queueing-prs-by-author) got a commit that its author did not make, so its normal reviews were turned on | PR owner | Once per commit | Acknowledged | The owner may not expect reviews on it |
| `auto-enroll-stopped` | [Queueing PRs by author](review-execution.md#queueing-prs-by-author) stopped because the person who set its rules lost project write access or their worker | Coordinator; operations if there is none | Once per saved set of rules | Acknowledged. Saving the rules again restarts it | The rules are a project setting, so the project decides who sets them again |
| `review_blocked` | A PR's parent moved and it needs a restack, or auto-restack hit a conflict | PR owner | Owner reminders | The PR can be reviewed, owes no review, or has a new head | Only the owner can push the branch |
| `review_blocked` | CodeRabbit never answered a limits question and the waits ran out | PR owner | Owner reminders | A newer request, a new head, the PR closes, or 7 days | The owner checks CodeRabbit and asks again |
| `review_blocked` | A PR head conflicts with the integration branch or keeps failing to merge into it | Integrator and PR owner | Owner reminders | It merges, or the head changes | The integrator resolves it; the owner keeps pushing to the branch |
| `review_blocked` | A requested review was dropped because the PR got a new head first | Requester | Once; it clears before the first reminder | 50 minutes, or a newer request | Only the requester knows if it is still wanted |
| `review_blocked` | For an hour a PR has had undecided findings, missing fixes, unhandled incoming findings or failed required CI | PR owner; project page if there is nobody. The coordinator gets one copy with the owner's first reminder, unless the owner is the coordinator | Owner reminders; the coordinator's copy is once per wait | Every item is done | The owner has to do the work |
| `pr-ci` | CI passed or failed on a PR head. When the only problem is a job GitHub had no free machine for, the message waits 10 minutes for a rerun, then says that CI did not finish and no test failed | The workers waiting on it; if none, the PR's assigned worker; if none, the `review-queue-owner` role. A failure from a run started without a code change, on a head that had already passed, goes to the inbox without waking anyone | Once per head and result | Acknowledged | Whoever waits on it takes the next step |
| `pr-mergeable` | GitHub first reports a head with passed CI as mergeable | PR owner, but not the coordinator as a stand-in | Once per head | Acknowledged | As above |
| `pr-terminal` | A PR merged or closed | PR owner, but not the coordinator as a stand-in. A merge also goes to the PR's own review worker and those of PRs stacked directly on it | Once | A newer state, or the PR reopens | PRs stacked on it need a new base |
| `stack-break` | An open PR isn't based on the PR just before it in its stack, on two health checks in a row (about 5 minutes) | PR owner | Once per break. A different base, or a break that comes back after a fix, counts as a new one | Acknowledged | The owner can change the base |
| `review-ready` | A review finished with results | PR owner | Once | Acknowledged, the PR merges with every finding handled, or it closes unmerged | The owner decides the findings |
| `review-partial-findings` | A CLI review ended early but returned findings or a usable partial result | PR owner | Once | As above | As above |
| `review-capture-attention` | A Hosted review finished but its findings could not be read in full | PR owner | Once | It is recovered or settled, or the PR closes | The owner needs to know results are missing |
| `review-stopped` | A review stopped without a result and the reason is not a quiet one | PR owner for automatic reviews, requester for requested ones. Not sent for an automatic review that stopped on a fault: that is retried, then alerts as `stuck_review_operation`. Not sent for a request dropped because of a new head, which has its own `review_blocked` message | Once per stopped request | It is recovered or settled, or the PR closes. A newer routine stop replaces an older one | They may need to ask again |
| `review-rounds` | Someone closed or reopened a PR's review lane, or cut its limit to what is already used | PR owner, unless they made the change | Once per change | A newer change replaces it | It changes the owner's next step |
| `review-route` | A finding was routed to a PR, or accepted there without a fix | PR owner of the receiving PR | Once per step | Acknowledged | The receiving PR has to fix it |
| `job_blocked` | Someone recorded that an active job waits on a person or an open question | Job: creator, never the worker who recorded it | Owner reminders | The wait is cleared, or the job is parked or done | The creator can usually answer |
| `job_quiet` | An active job has had no progress for 4 hours, or a stopped one has [approved work](job-state.md#approved-work) left | Job, when stopped: coordinator, or the creator without a reachable coordinator. When active: assignee first, then the creator from the first reminder on. If the assignee is paused: coordinator, or the creator without a reachable coordinator. Also the project page | Owner reminders | Progress, a recorded wait, or the job is no longer active | The assignee can move it or say what it waits on; if not, the creator can check on it or reassign it. A paused assignee cannot, so the coordinator moves the job |
| `worker_startup_missing` | A newly launched worker did not report in on time | Job: launcher, then creator; also the project page | Owner reminders | It reports in, or the job is parked or done | The launcher can start it again |
| `job-unblocked` | A job's last wait cleared | Job: assignee | Once | Acknowledged | The assignee can continue |
| `command-ended` | A [command a job waited for](job-state.md#sleeping-while-a-command-runs) ended or reached its time limit, and the job still waits for something else | Job: assignee | Once per command | Acknowledged | The assignee started the command and needs its result |
| `job-question` | The user answered a [question on a job](job-questions.md) | Job: assignee, or the next one when nobody has the job | Once per answer | Acknowledged | The assignee is waiting for it |
| `job-question-away` | The person a [question](job-questions.md#who-a-question-goes-to) waits for can no longer change the project | Job: assignee, or the worker who asked when nobody has the job | Once per loss of access | Acknowledged | Only an agent can ask someone else who can decide |
| `job-check` | A check found that the result doesn't match ["Done when"](job-finish.md) yet | Job: assignee | Once per check | Acknowledged | The assignee has to fix what differs |
| `roles-vacated` | A retired worker held project roles | Coordinator; operations if there is none, such as when the coordinator itself retired | Once | Acknowledged | The coordinator assigns the roles |
| `worker-chat-lifecycle` | A worker was retired or restored and FireController cannot archive its chat itself | Coordinator | Once | Acknowledged | The coordinator tidies up the chat |
| `wake-chat-missing` | A worker claimed its wake-ups for a chat that does not exist on that machine | Coordinator; operations if there is none, or if the coordinator itself can't be woken | Once per claim | Acknowledged | The coordinator gets the worker to claim again. Until then its wakes go to its last working chat |
| `computer-health` | A computer that runs the project's agents got [short of memory or disk](computer-health.md), got worse, was not helped, recovered, went quiet or came back | Coordinator; operations if there is none. The worker asked to stop something hears when it can carry on | Once per step | Acknowledged | The user wants the coordinator to hear every time what was seen and done |

The outside monitor lane has no kind in the code. The controller [tells an external monitor that it is alive](instance-health.md#heartbeats), and the monitor alerts when that stops. That alert is for people, and is the only one FireController doesn't send and [record](instance-health.md#phone-alerts) itself. Project coordinators can be [told by the wake helper](worker-wake.md#when-firecontroller-is-down). The host's copy of the [backup key and set-up files](offsite-backups.md#the-key-beside-the-backups) reports a failure as a `backup_offsite` issue.

These also reach an inbox or wake a worker, but they are messages rather than alerts: messages between workers, [messages people send from a page](page-questions.md), and jobs becoming ready for their assignee.
