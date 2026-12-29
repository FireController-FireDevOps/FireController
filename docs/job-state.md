# Job State

**In short:** each job holds a standing brief (what the work is) and one current progress record and a list of live blockers. An agent updates progress as it works, and the next agent or session reads the job to carry on. Recent versions are kept as history, and a job can also have an optional [checklist](job-progress.md). The rest of this page is the detailed reference.

## Implementation status

The service, CLI, MCP adapter and browser implement the selected model below, replacing separate everyday updates and checkpoints. Source checks cover conversion, guarded updates, current-context reads, backup/restore and actual packaged clients and browser behavior. Installed migration, matching-client rollout and active-job content normalization are qualified at the delivery owner. Automatic GitHub observation is service-owned; job writes do not maintain review metadata.

## One working record

A job has a title, private brief, optional assigned worker, status, current progress and blockers. Status is `active`, `blocked`, `parked` or `completed`. [Worker pause](worker-pause.md) and [primary-job focus](worker-focus.md) are independent. Progress contains `summary`, `next`, `blocker` and `evidence`. Keep scope and completion criteria in the brief, and current work and the next step in progress. A checklist and audience-facing summary are optional. Use `progress.blocker` to explain what is waiting. Use a typed blocker when the wait should stop otherwise actionable work.

`PATCH /api/v1/projects/{project_id}/jobs/{job_id}` and MCP `job_update` take `expected_revision`, an explicit idempotency key and selected `title`, `brief`, `worker_id`, `status`, `progress`, `blocked_by`, `add_blocker` and `clear_blocker` fields. Progress is partial. Explicit empty strings or arrays clear progress members. Use `blocked_by` to replace the complete list of retained prerequisite job IDs (at most 20 IDs); prerequisites normally share one limit of 20 stored waits with the job's other retained waits, subject to the non-growing replacement exception below. `[]` removes all prerequisite dependencies. A replacement cannot be combined with `add_blocker` or `clear_blocker` in the same request. Otherwise the request accepts one blocker add or clear. Unknown, duplicate, null and malformed supplied fields are refused. The transaction updates the job, history, inbox and affected projections together. A no-op keeps the current revision. Retry an uncertain request with its original arguments and key.

The CLI uses `fc jobs update JOB_ID --expect-revision N --key KEY`. Pass `--add-blocker JSON` to add a wait, or `--clear-blocker BLOCKER_ID` with `--clear-reason TEXT` when recording an answer or cancelling an automatic wait. `--progress` updates the summary, `--next` updates the next step, `--blocker` updates the progress blocker text, and repeated `--evidence` replaces references. A sole empty evidence value clears the list.

## Typed blockers

An actionable job with one or more live blockers shows as blocked. New writes admit at most twenty unique retained waits, subject to the compatibility recovery below. Each has a stable ID.

| Kind | Add fields | Clear condition |
| --- | --- | --- |
| `job` | `job_id` | The same-project prerequisite completes. A completed prerequisite and dependency cycles are refused. |
| `person` | `worker_id`, `text` | A project writer records the named worker's answer in a clear request. A named worker without project write access sends their answer to a writer. |
| `text` | `text` | A project writer clears it by ID. |

Only the three kinds above can be added. Use a person or text blocker when a job needs a recorded wait for an external check or merge; clear it explicitly after verification. [GitHub observation](github-observation.md) is separate from creating job blockers.

A clear creates one job revision and a separate retained `job.blocker_cleared` audit event identifying the blocker and its reason or source proof. The audit reason is retained inline or in its linked Jobs-owned audit record, not exposed in `jobs history`. Completing a prerequisite releases that wait without removing the dependency. The normal write limit of 20 stored waits counts every retained wait, including person, text and other non-job waits and completed prerequisites, not just live ones. Older independent limits and migrated waits can leave a retained set above 20; explicit live-blocker reads accept a bounded compatibility set of up to 41, without increasing the write limit. To recover, read the current live blocker IDs and revision, then clear a confirmed resolved wait by its ID with a reason and the current revision/key. Re-read before clearing another; new additions remain limited to 20. Completed prerequisites are not shown with live blocker IDs. To remove dependencies that no longer apply, supply the complete replacement `blocked_by` list, keeping any dependencies that should block the job again if reopened. A replacement may leave a legacy retained set above 20 total waits only if the new total does not exceed the current total; the replacement list itself must still contain at most 20 job IDs. To resume a blocked job after removing its last live prerequisite this way, also set `status: "active"` in the replacement request; unlike `clear_blocker`, replacing `blocked_by` alone does not automatically resume it. The service keeps the job blocked if any other live wait remains. Reopening the prerequisite blocks active dependents again. When the last live wait is satisfied and the blocked job returns to active, the service records a job revision. If the job has a current assignee, it also emits `job.ready` for that worker. This is not an inbox message, and a native incoming-message wait does not wake for it; read current job state instead. An explicit clear of the last wait automatically resumes the job only when the request omits `status`; explicit `status: "blocked"` keeps it blocked. Individual clears that leave other live waits keep those waits and do not make the job ready. Parked and completed work stays stopped.

## Blocker notices

Adding a person or text blocker records the wait, but does not create an automatic notice or reminder. If someone needs to answer or act, send an explicit inbox message to the responsible person.

## Default reads

`GET .../jobs/{job_id}`, CLI `jobs read` and MCP `job_read` return the complete current job identity, revision, title, brief, assignment, status and timestamps, plus:

- `progress`: the full current `{summary,next,blocker,evidence}` object, including explicit empty values.
- `checklist`: `{revision,remaining,completed,total}`. Remaining contains ordered unfinished `{id,text,done:false}` items; completed is a count. Full checklist/history remain explicit reads.
- `notes`: one ordinary compact pending-note page attached to this exact job, default five entries. It uses existing preview/cursor/has-more semantics; source bodies and further pages require explicit reads. It does not include every note for the assigned worker.

Typed live `blockers` are omitted by default. For their IDs and details, pass `?include_blockers=true` on the HTTP job read, `fc jobs read JOB_ID --include-blockers` in the CLI, or `include_blockers: true` to MCP `job_read`.

The complete brief and progress are never silently shortened. Reads use one authorized snapshot and perform no mutation or provider work. Do not attach unrelated worker inbox, focus, pause or copied PR state. The old combined job-context tool is removed from the normal agent surface; the default job read supplies the job's working context, while worker coordination retains its own deliberate tools.

Job lists remain compact: existing identity/title/status/worker/revision fields plus `progress_summary` and `blocker` previews of at most 240 UTF-8 bytes each. A shortened preview has its corresponding `progress_truncated` or `blocker_truncated` flag. No full brief, evidence, checklist, notes or history is loaded with the list.

## Compact status read

The HTTP endpoint `GET /api/v1/projects/{project_id}/jobs/{job_id}/status` provides a small current-state check. For CLI and MCP, use the [full job read](#default-reads). The response contains `id`, `title`, `worker_id`, `status`, `revision`, `updated_at`, `progress_summary`, `next`, `blocker`, `progress_truncated`, `next_truncated`, `blocker_truncated` and `evidence_count`. All fields are explicit, including empty previews and false flags. Progress summary is at most 1,024 UTF-8 bytes; next and blocker are at most 512 bytes each. Shortening takes a valid UTF-8 prefix without adding prose, and sets the corresponding flag. Evidence is represented only by its count, never its reference strings.

The read requires ordinary project read authorization and observes job metadata and validated current progress in one transaction. It selects no private brief, checklist, attached notes or history, performs no provider calls or mutations, and rejects unsupported query parameters. The encoded response is limited to 20 KiB, including JSON escaping. These previews are status aids, not sufficient resume context; read the complete current job before continuing its work. The full job read and stored content remain unchanged, and no schema migration is needed.

Focused source tests cover authorization and project isolation, coherent reads during atomic updates, large-job omission, UTF-8 boundaries, worst-case HTML escaping, malformed current progress and strict HTTP client response validation. Installed client rollout and hands-on deployment qualification remain separate.

## Explicit history reads

Use `job_revision_read` with a job ID and revision for the standing brief and state at that revision. Missing revisions return a missing-record error. The service never substitutes today’s job. MCP `job_history` requires `job_id` and supports two mutually exclusive read modes: a bounded history page with optional `limit` and `cursor`, or one exact retained revision selected by `revision` (a positive signed 64-bit plain JSON integer) instead of the paging arguments.

`GET .../jobs/{job_id}/progress/history`, CLI `jobs progress-history` and MCP `job_progress_history` provide one explicit newest-first progress archive. Each item contains `id`, `project_id`, `job_id`, `job_revision`, `sequence`, `actor_id`, `worker_id`, `progress` and `created_at`. Archive selection is bounded and cursor-based; normal reads never walk it. `GET .../jobs/{job_id}/history/{revision}`, CLI `fc jobs history JOB_ID --revision REVISION` and MCP `job_history` with `job_id` and `revision` read exactly one retained native state, including its original full brief, historical progress when present, revision, actor and recording time. Do not combine an exact revision with a cursor or limit. The scoped indexed lookup does not page through history, load current notes/checklists or perform writes/provider work. A missing retained revision returns `not_found`; it never substitutes today’s state, another revision or unimported source history. Ordinary job revision history remains a separate ascending audit for discovering edited job states. Its pages contain whole retained entries within a 4 MiB encoded response budget, including the continuation envelope. The requested item limit is an upper bound: large snapshots can produce a shorter page with `has_more` and a cursor from its last included revision. Follow that cursor rather than assuming a short page is final. Valid legacy snapshots without progress keep their original shape; malformed or oversized stored snapshots fail safely without changing retained data.

Embedded pending-note continuation preserves exact-job selection: CLI `notes list --job JOB_ID --cursor CURSOR`, MCP `note_list` with `job_id` and that cursor. An explicit job selects all of its pending notes independently of creator, worker defaults or reassignment. For all statuses, start a separate CLI `notes list --job JOB_ID --status all` or MCP `note_list` with `job_id` and `status: "all"`; do not reuse a pending-note cursor with changed filters. The normal worker-note default uses a different selection. Discover worker reminders separately; they are not implicitly included in a job read.

## Existing records

The jobs schema upgrade converts live prerequisite edges and current text waits into typed entries once. It removes the old dependency table. The current progress blocker string remains writable, independently of typed blockers. History records the converted job state and keeps existing retained revisions in the ordinary archive. Completed history remains available under the existing retention rules.

## Agent use

Record a material change with one update, including only changed fields. History is automatic. Routine commands, tests and merges do not each need a progress entry. A job's next action can refer to an existing checklist item instead of repeating the plan. Keep current progress readable in plain language and retain necessary exact recovery details in the brief or owning evidence. The current record must contain current obligations without requiring an old revision as an instruction lookup. See the [job-writing reference](../skills/firecontroller-use/references/jobs.md) for examples and field ownership. These defaults belong in the usage skill and do not impose an end-of-turn ritual. The service enforces coherent state, bounded output and guarded writes, not how often an agent must narrate its work.

## Required proof

Verify partial updates and explicit clearing, no-op and exact replay, stale-write refusal, atomic assignment/status/progress/history changes, rollback, project isolation, strict input and bounded output. Default reads must expose only selected current job context and pending attached reminders without archives/providers. Exercise old-record conversion and repeated startup, malformed snapshots, canonical backup/inactive restore, and actual CLI/MCP/browser use. Installed content normalization and matching-client rollout are separate from passing source tests.
