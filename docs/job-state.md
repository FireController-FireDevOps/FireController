# Job State

**In short:** each job holds a standing brief (what the work is) and one current progress record and a list of live blockers. An agent updates progress as it works, and the next agent or session reads the job to carry on. Recent versions are kept as history, and a job can also have an optional [checklist](job-progress.md). The rest of this page is the detailed reference.

**When changing how jobs work in FireController's code:** jobs exist so work isn't lost and people can see what's happening. Don't add states, fields or steps that someone has to keep tidy without good justification. This is about building the feature, not about keeping your own job up to date.

## Implementation status

The service, CLI, MCP adapter and browser implement the selected model below, replacing separate everyday updates and checkpoints. Source checks cover conversion, guarded updates, current-context reads, backup/restore and actual packaged clients and browser behavior. Installed migration, matching-client rollout and active-job content normalization are qualified at the delivery owner. Automatic GitHub observation is service-owned; job writes do not maintain review metadata.

## One working record

A job has a title, private brief, optional assigned worker, status, current progress and blockers. Status is `active`, `blocked`, `parked` or `completed`; a completed job was [done or dropped](job-finish.md#done-or-dropped). [Worker pause](worker-pause.md) and [primary-job focus](worker-focus.md) are independent. Progress contains `summary`, `next` and `evidence`. Keep scope in the brief, what finished looks like in ["Done when"](job-finish.md), and current work and the next step in progress. A checklist and audience-facing summary are optional. Use a text blocker to record why a parked job is waiting.

`PATCH /api/v1/projects/{project_id}/jobs/{job_id}` and MCP `job_update` take `expected_revision`, an explicit idempotency key and selected `title`, `brief`, `worker_id`, `status`, `progress`, `add_blocker`, `clear_blocker`, `quiet_timeout_seconds` and [`what_changed`](job-summaries.md#what-changed), and [`done_when`, `needs_check`, `result`, `check`, `check_off_reason` and `dropped`](job-finish.md), [`approved_work`](#approved-work), [`asked_by`](#who-asked-for-it) and [`show_visitors`](#whether-visitors-see-it) fields. Progress is partial. Explicit empty strings or arrays clear progress members. The request accepts one blocker add or clear. Unknown, duplicate, null and malformed supplied fields are refused. The transaction updates the job, history, inbox and affected projections together. A no-op keeps the current revision. Retry an uncertain request with its original arguments and key.

The CLI uses `fc jobs update JOB_ID --expect-revision N --key KEY`. Pass `--add-blocker JSON` to add a wait, or `--clear-blocker BLOCKER_ID` with `--clear-reason TEXT` when recording an answer or cancelling an automatic wait. `--progress` updates the summary, `--next` updates the next step and repeated `--evidence` replaces references. A sole empty evidence value clears the list.

## Typed blockers

An actionable job with one or more live blockers shows as blocked. New writes admit at most twenty unique waits. Each has a stable ID. Older independent limits and migrated waits can leave a retained set above twenty; current live-blocker reads accept up to 41 for recovery. Read the live blocker IDs and revision, clear one confirmed resolved wait by its ID with its reason and the current revision and key, and reread before clearing another. New additions remain limited to twenty.

| Kind | Add fields | Clear condition |
| --- | --- | --- |
| `job` | `job_id` | The same-project prerequisite is done or dropped; the message says when it was dropped. A completed prerequisite and dependency cycles are refused. |
| `job_changed` | `job_id`, `since_revision` | The next revision of another job in the project, including completion. Give the last revision you saw. If it already changed, read it now. A plain `job` wait still waits for completion. |
| `pr_merged` | `pull_number` | GitHub confirms a merge in the project's bound repository. A closed, unmerged PR leaves the wait open for an explicit decision. |
| `ci` | `pull_number` | The PR's current comparison passes the verified required gate for the repository's final branch. A push moves the comparison. Closed and merged PRs also end this wait, with the outcome recorded when passing CI was unproven. |
| `command` | `command_id`, `wait_seconds`, `text` | A long command on the worker's machine ends, or the time limit passes. See [Sleeping while a command runs](#sleeping-while-a-command-runs). |
| `date` | `until` | A UTC time to the second, for example `2027-01-31T12:00:00Z`, arrives. One date per job. |
| `codex_usage` | `worker_id` | A fresh [usage reading](computer-health.md#codex-usage) on that worker's current Codex computer permits wakes. An expected reset alone is insufficient. |
| `idea` | none | Keep a parked idea quiet. Use this alone, and clear it when starting work. |
| `person` | `worker_id`, `text` | A project writer records the named worker's answer in a clear request. A named worker without project write access sends their answer to a project writer. |
| `text` | `text` | A project writer clears it by ID. |

GitHub waits use the [existing observer](github-observation.md). A blocker can cause observation of an unqueued PR without enrolling it for review. A new `pr_merged` wait for a PR already observed as merged prompts a fresh metadata check on the next eligible turn. Only a verified merge clears the wait. Account limits and retries still apply. Missing capability, unknown gate authority, stale comparisons and failed checks leave CI waits open.

A clear creates one job revision recording the blocker, reason or source proof, and outcome. Completing job prerequisites records clears in the same transaction. Clearing the last blocker returns the blocked job to active and adds one controller inbox message for its current assignee when the clear omits `status`. An explicit `status: "blocked"` keeps the job blocked even though its last blocker is gone. An unassigned job still becomes active, but no worker receives an unblock message. Individual clears that leave other live waits keep those waits and send no unblock message. Parked and completed work stays stopped.

## Parked jobs

When parking a job, add the wait in the same edit. After creating a parked job, add it with the first update. Use `job` for a batch, naming the release job that closes after live checks. A merge alone cannot prove that the batch is live. For an idea the user chose to leave alone, use `{"kind":"idea"}` and clear any withdrawn approval.

When the last wait ends, the job stays parked. The next deadline check groups these jobs into one inbox message per assignee, falling back to the coordinator for unassigned jobs. A dropped prerequisite is flagged. Questions have their own answer notice. After seven days a person or text wait gets one request to check it again. This leaves the wait intact. [Approved work](#approved-work) keeps its own protection.

The coordinator gets one list of older parked jobs with no recorded wait, even if assigned. A newly parked job with no wait gets a day to record one. The notice and its receipt commit together. A new wait or a new period of parking starts a fresh decision. Only a list exceeding the inbox message limit continues on the next check.

## Sleeping while a command runs

A worker that is only waiting for a build, a test run or another long command on its own machine can end its turn and be woken when the command ends. It costs nothing meanwhile.

1. The worker starts the command so that it runs apart from its chat, with a command runner that gives it an ID. It carries on with any other useful work.
2. When nothing else is left, it adds a `command` blocker with that ID, what the command is, and the longest wait in seconds (from one minute to 24 hours). The job shows what it waits for, on which machine and until when. This is how a sleeping worker differs from one that just stopped: a job without a wait still becomes [quiet](#quiet-work).
3. The [wake helper](worker-wake.md#commands-that-workers-wait-for) on that machine looks the command up once a minute and reports its exit status. The blocker clears and the worker gets one message with the result, even when the job still waits for something else. A crash, a runner that gave up and a machine restart all show up as what the runner says about that ID.
4. If no report arrives by the time limit, the service ends the wait itself. The message then says that nothing is known, not that the command stopped.

The blocker is refused with `command_wait_unreachable` when the job's worker has no Codex or Claude Code chat registered for wake-ups, because nothing could wake it. That includes chats that share a worker whose wake-ups go elsewhere: they keep waiting in the chat. FireController knows neither the command runner nor the command's output; it holds the ID and the worker's own words. A [paused](worker-pause.md) worker gets the message when it is resumed. FireController cannot tell whether other work was still possible when the worker went to sleep.

## Blocker notices

A person or text blocker on active work opens one owned notice to the creator or current project coordinator, excluding the setter. Adding more person-facing waits shares the original reminder schedule. Clearing the remaining person-facing waits, parking or completing the job withdraws the notice. Automatic waits alone stay quiet. See [owned conditions](instance-health.md#owned-conditions).

A [question to the user](job-questions.md) that holds the whole job adds its own linked wait. It sends no notice to the creator, and only settling the question clears it.

## Who is working on it

Every unfinished job says whether anyone is working on it and when it last moved. FireController works this out from what it recorded; an agent can't set it. A job read and the job list include it as `work` when the request has the header `X-FC-Job-Finish: 1`, and the website shows it on the job page and in the job list. With the header `X-FC-Job-Summary-Revision: 1`, a job read also returns `summary_revision`, the shareable summary's own revision (0 when there is none), for [what_changed.expected_revision](job-summaries.md#what-changed).

| `state` | When |
| --- | --- |
| `waiting` | The job has a live blocker. An active job also waits during a confirmed Codex usage hold. On a parked job only another job, a PR, CI, a command, a date, Codex usage or an open question to the user counts. |
| `working` | It is active, its assignee is neither paused nor retired, and it moved within its quiet threshold. |
| `nobody` | Anything else. `reason` is `parked`, `stopped` (blocked without a blocker), `unassigned`, `worker_paused`, `worker_retired`, `quiet`, `unreachable` or `no_answer` (see [quiet work](#quiet-work)). |

A job moves when its progress, assignee, status, ["Done when", result or check](job-finish.md) or approved work changes, or its last blocker clears. A new title, brief or message doesn't count. FireController sees job records, not what a chat is doing, so an agent that works for hours without an update shows as quiet.

### Who asked for it

`asked_by` is the person who asked for the job, by name or ID from the [people on the project](job-questions.md#people-and-their-inboxes). An agent sets it when it creates the job, or later. Questions on the job then go to that person. FireController keeps which worker said so, and never fills it in by itself: an older job has none until an agent adds it. An empty string clears it.

### Whether visitors see it

`show_visitors` says whether [signed-out visitors](public-site.md#looking-round-as-a-visitor) may see the job's title, status, worker and What changed notes, while the project's switches are on. Whoever creates the job decides, and anyone who can edit the job can change it later, also when it is finished. Leave it false when those mention security, sign-ins, servers, backups or someone's own computer. A job without an answer is hidden, which covers older clients and imports.

### Approved work

`approved_work` says, in a line, what the user has said yes to on this job and isn't finished. An agent writes it when the user approves something that isn't being done straight away, shortens it as parts finish, and empties it when nothing is left. The job [can't finish](job-finish.md#approved-work) before that. It holds 1,000 bytes. The user's yes itself is not checked: the job shows which worker recorded it.

While it is set, an agent can't park the job and forget it: see below. When the user says "not now", that takes the approval back: the agent empties the field when it parks the job, and writes the reason in progress. Such a job raises no alert.

## Quiet work

An active job with zero live blockers becomes quiet after four hours without a real progress change. Creation, reactivation, reassignment and final unblock start a new quiet interval. An ordinary title edit or message does not renew it. A job-specific `quiet_timeout_seconds` or `--quiet-timeout-seconds` from 1 to 2592000 overrides the [typed setting](settings.md). Zero restores its effective default.

A quiet-work notice goes to the job's assigned worker at the next monitor check, or to the creator or current project coordinator when there is no active assignee. From the first reminder, one hour later, it goes to the creator or coordinator. It then repeats every four hours (the project's reminder settings) until progress resumes, the job gains a live blocker, or it stops being active. When the assigned worker is [paused](worker-pause.md), the notice skips it and goes to the project coordinator, or to the creator when the coordinator is missing or paused too. It gives the pause reason. For a job with its result recorded and only its [check](job-finish.md#the-check) missing, the notice says that. Pausing the worker later moves the next reminder there, without an extra notice. What happened to the job's agent goes into the [job's history](job-history.md) once each, until the job moves again: `quiet` when FireController asked it, `unreachable` when nothing can wake it or its last wake failed, and `no_answer` when four hours after asking the job still hasn't moved. The job then shows `unreachable` or `no_answer`.

A parked job, or a blocked one without a blocker, also counts as quiet while it has [approved work](#approved-work) left. That notice goes to the project coordinator, or to the job's creator when the coordinator is missing or paused, because whoever stopped the job won't move it. It stops when the job is active again, waits for a job, PR, CI, date, Codex usage or an open question to the user, or has no approved work left. A one-time request to review a manual wait doesn't replace this reminder.

### When usage runs out

While a [fresh reading](computer-health.md#codex-usage) holds the assignee or a worker named by a live blocker, the job's quiet clock, blocker notices, reminders, escalation to the coordinator and time to answer pause together. They resume with the time they had left. A new blocker during a hold gets its first notice on recovery if still open. This also protects approved work on a parked job. An unassigned job with no named worker has no such hold.

Overlapping holds count once. A restart keeps elapsed time. Expired readings cannot keep the clock stopped. A hold changes neither the time of real progress nor the history of prior messages. Startup deadlines and service faults keep their own schedules.

The existing [stuck work display](instance-health.md#stuck-work) shows the condition separately from fault alerts.

## Default reads

`GET .../jobs/{job_id}`, CLI `jobs read` and MCP `job_read` return the complete current job identity, revision, title, brief, assignment, status and timestamps, plus:

- `progress`: the full current `{summary,next,evidence}` object, including explicit empty values.
- `blockers`: live typed entries including their IDs. `quiet_timeout_seconds` gives the job override, with zero selecting the typed default.
- `created_by` and `instructions_by`: `{writer,worker_id}` for the worker that created the job and the one that last changed its brief. `writer` is `coordinator`, `other_worker`, or `unknown` with no `worker_id` when none was recorded: an imported job, a call without a worker identity, or a brief last changed before this was recorded. Reassigning a job, or changing its title, status, progress or checklist, doesn't move `instructions_by`. The job page shows who created the job, adds who last changed the brief only when that was someone else, and leaves out an unknown writer.
- `checklist`: `{revision,remaining,completed,total}`. Remaining contains ordered unfinished `{id,text,done:false}` items; completed is a count. Full checklist/history remain explicit reads.
- `notes`: one ordinary compact pending-note page attached to this exact job, default five entries. It uses existing preview/cursor/has-more semantics; source bodies and further pages require explicit reads. It does not include every note for the assigned worker.

`coordinator` means the worker holding the project's [coordinator role](project-roles.md) now, not when the job was written. The two fields record who acted: they are not proof of authority and refuse nothing. The website can't create or edit jobs, so a website sign-in never appears here. A client gets them by sending `X-FC-Job-Writers: 2`, as `fc` and the MCP adapter do, because older clients refuse fields and writers they don't know. The internal event for each job revision holds the writer, so there is no schema step and an older build ignores it. A job edited by such a build reads as `unknown` until its brief next changes.

The complete brief and progress are never silently shortened. Reads use one authorized snapshot and perform no mutation or provider work. Do not attach unrelated worker inbox, focus, pause or copied PR state. The old combined job-context tool is removed from the normal agent surface; the default job read supplies the job's working context, while worker coordination retains its own deliberate tools.

Job lists remain compact: existing identity/title/status/worker/revision fields plus `progress_summary` and `blocker` previews of at most 240 UTF-8 bytes each. A shortened preview has its corresponding `progress_truncated` or `blocker_truncated` flag. No full brief, evidence, checklist, notes or history is loaded with the list.

## Compact status read

`GET /api/v1/projects/{project_id}/jobs/{job_id}/status`, CLI `jobs status JOB_ID` and MCP `job_status_read` with `job_id` provide a small current-state check. The response contains `id`, `title`, `worker_id`, `status`, `revision`, `updated_at`, `progress_summary`, `next`, `blocker`, `progress_truncated`, `next_truncated`, `blocker_truncated` and `evidence_count`. All fields are explicit, including empty previews and false flags. Progress summary is at most 1,024 UTF-8 bytes; next and blocker are at most 512 bytes each. Shortening takes a valid UTF-8 prefix without adding prose, and sets the corresponding flag. Evidence is represented only by its count, never its reference strings.

The read requires ordinary project read authorization and observes job metadata and validated current progress in one transaction. It selects no private brief, checklist, attached notes or history, performs no provider calls or mutations, and rejects unsupported query parameters. The encoded response is limited to 16 KiB, including JSON escaping. These previews are status aids, not sufficient resume context; read the complete current job before continuing its work. The full job read and stored content remain unchanged, and no schema migration is needed.

Focused source tests cover authorization and project isolation, coherent reads during atomic updates, large-job omission, UTF-8 boundaries, worst-case HTML escaping, malformed current progress and strict client response validation. CLI/MCP tests exercise the same native route without context fanout. Installed client rollout and hands-on deployment qualification remain separate.

## Explicit history reads

[A job's history](job-history.md) shows everything that happened on a job in one list. The reads below are the exact archives behind parts of it.

`GET .../jobs/{job_id}/progress/history`, CLI `jobs progress-history` and MCP `job_progress_history` provide one explicit newest-first progress archive. Each item contains `id`, `project_id`, `job_id`, `job_revision`, `sequence`, `actor_id`, `worker_id`, `progress` and `created_at`. Archive selection is bounded and cursor-based; normal reads never walk it. `GET .../jobs/{job_id}/history/{revision}`, CLI `jobs revision JOB_ID REVISION` and MCP `job_revision_read` read exactly one retained native state, including its original full brief, historical progress when present, revision, actor and recording time. The scoped indexed lookup does not page through history, load current notes/checklists or perform writes/provider work. A missing retained revision returns `not_found`; it never substitutes today’s state, another revision or unimported source history. Ordinary job revision history remains a separate ascending audit for discovering edited job states. Its pages contain whole retained entries within a 4 MiB encoded response budget, including the continuation envelope. The requested item limit is an upper bound: large snapshots can produce a shorter page with `has_more` and a cursor from its last included revision. Follow that cursor rather than assuming a short page is final. Valid legacy snapshots without progress keep their original shape; malformed or oversized stored snapshots fail safely without changing retained data.

Embedded pending-note continuation preserves exact-job selection: CLI `notes list --job JOB_ID --cursor CURSOR`, MCP `note_list` with `job_id` and that cursor. An explicit job selects all of its pending notes independently of creator, worker defaults or reassignment. For all statuses, start a separate CLI `notes list --job JOB_ID --status all` or MCP `note_list` with `job_id` and `status: "all"`; do not reuse a pending-note cursor with changed filters. The normal worker-note default uses a different selection. Discover worker reminders separately; they are not implicitly included in a job read.

## Existing records

The jobs schema upgrade converts live prerequisite edges and current text waits into typed entries once. It removes the old dependency table and current blocker write fields. History records the converted job state and keeps existing retained revisions in the ordinary archive. Completed history remains available under the existing retention rules.

## Agent use

Record a material change with one update, including only changed fields. History is automatic. Routine commands, tests and merges do not each need a progress entry. A job's next action can refer to an existing checklist item instead of repeating the plan. Keep current progress readable in plain language and retain necessary exact recovery details in the brief or owning evidence. The current record must contain current obligations without requiring an old revision as an instruction lookup. See the [job-writing reference](../skills/firecontroller-use/references/jobs.md) for examples and field ownership. These defaults belong in the usage skill and do not impose an end-of-turn ritual. The service enforces coherent state, bounded output and guarded writes, not how often an agent must narrate its work.

## Required proof

Verify partial updates and explicit clearing, no-op and exact replay, stale-write refusal, atomic assignment/status/progress/history changes, rollback, project isolation, strict input and bounded output. Default reads must expose only selected current job context and pending attached reminders without archives/providers. Exercise old-record conversion and repeated startup, malformed snapshots, canonical backup/inactive restore, and actual CLI/MCP/browser use. Installed content normalization and matching-client rollout are separate from passing source tests.
