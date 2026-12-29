# Writing and maintaining jobs

Read when creating, substantially rewriting or cleaning up a job. Routine updates use the current fields and local help without reopening this guide.

## Give each fact one home

- **Title:** the outcome in a short, understandable phrase.
- **Brief:** scope, constraints and completion criteria. Use useful Markdown headings and lists; ordinary prose needs no fixed template. Refer to existing authoritative workflow for reusable operating rules, retaining task-specific exceptions and human authority explicitly.
- **Progress summary:** current position, not a cumulative log of commands, reviews or test runs.
- **Next:** the immediate useful action, or the action after a named dependency/resumption. Refer to an existing checklist step instead of copying the plan.
- **Blocker:** `progress.blocker` explains what prevents progress. It does not create a typed wait, change job status, or notify anyone. Add a typed blocker for a real dependency that should stop active work. Clear resolved person or text blockers; completion satisfies a job blocker automatically. Keep the job blocker while the dependency still applies, so reopening the prerequisite blocks this job again. Leave the progress text empty when nothing blocks the job.
- **Evidence:** pointers to native findings, changes, tests or documents supporting the record. Keep exact technical recovery information with the work that needs it.
- **Checklist, optional:** distinct unfinished steps worth checking off. It is not another copy of the brief.
- **Attached note, optional:** a distinct unresolved reminder or source record. Resolve a reminder when handled; substantial separate work becomes another job. Do not move every technical paragraph into notes merely to make the card shorter.

A shareable job summary is optional audience-facing prose with an independent publication boundary. Ordinary job work does not require another human-facing summary or a publication-maintenance step. In the browser, open the job from Jobs to see its Current progress section; detailed instructions remain in the full job brief.

## Make the current position easy to understand

Prefer a complete plain-language thought over internal abbreviations and inventories. Technical names and IDs belong where necessary to act; do not remove exact recovery information or weaken constraints just to shorten text. Compact progress should explain what the detail means.

For a paused job:

- **Progress:** Work paused after local checks completed. Unpublished changes are saved.
- **Next:** When resumed, publish the prepared changes and continue outstanding review fixes.
- **Blocker:** Waiting for your instruction to resume. This is progress text; when an answer is a prerequisite to otherwise active work, record a typed wait. Use a person blocker when the responsible human has an eligible project worker ID; otherwise use a text blocker. Send the question separately through an authorized channel.

The full job can retain a short, clearly labelled resume section identifying saved changes and remaining validation. Review findings and their exact decisions/fix proof remain in native review records rather than a duplicated review inventory in the brief.

## Keep current instructions current

A current job must be usable without retrieving an old job revision for missing standing instructions. Bring still-relevant scope, constraints and unresolved obligations into the current brief, checklist or attached record; use an existing authoritative document for genuinely separate maintained detail. Do not hide the current task behind “read revision X.”

Use `jobs history JOB_ID --revision N` or `job_history` with `job_id` and `revision` for exact historical comparison. To discover revisions, page job history with the returned cursor and no revision selector. Historical evidence does not revive superseded instructions or approvals. Update the current brief and progress; history retains earlier versions subject to [database retention](../../../docs/database-retention.md). An exact-revision lookup can return `not_found` after the revision ages past the configured horizon and has at least 20 newer revisions. Keep evidence that must outlast job history in the appropriate authoritative record.

## Fold in new directions, don't append them

When the human changes how a job is done, edit the brief so it reads as the current rules: change the rule the direction affects, and delete what it supersedes. Do not append dated "OWNER DECISION" or "DIRECT DIRECTION" paragraphs; history records the worker's edit and when it occurred, not necessarily the human who gave an instruction outside the job. Remove a hold once it is lifted, an approval once it is used, and a temporary rule once its end condition passes. If a rule is still worth its provenance, one short clause (for example "Ben, 9 Dec") is enough.

Put each direction where it belongs:

- A rule for how this job is always done: the brief.
- A rule for how this worker works on every job: the existing human-approved standing reference, not each job.
- A one-off for one PR, finding or deadline (an extra round, an over-cap exception, a split): the job or note that owns that piece of work, resolved when used.

## Spawn a job for new work

Create a separate job, added as a `job` blocker where it gates this one, when new work has its own outcome and its own end: a design, a split, an investigation, a fix outside this job's scope, or anything another worker should own. Keep the original job's brief at its standing scope and put the new job's id in progress while it matters. A long-running or standing job grows only its current position, never a list of every task it has touched. If the brief or progress keeps needing new sections, that is the signal to spawn.

## Edit only what changed

Use `job_revision_read` with the job ID and revision when the original brief matters. A separately authored summary uses `job_summary_read` and `job_summary_set`. Read both revisions before replacing it. Writing a summary does not publish it.

`job_update` takes a partial `progress` object with optional `summary`, `next`, `blocker` and `evidence`. CLI `--progress` writes summary and `--blocker` writes the blocker text; omitted fields stay unchanged. Explicit empty values clear old next/blocker/evidence. Use current revisions and retain the exact request/key if its result is unknown.

For one completion or reopen, read the full ordered checklist with `jobs checklist JOB_ID` or `job_checklist_read`; it includes completed item IDs. CLI: `jobs checklist-item --done true|false --expect-checklist-revision N --key KEY -- JOB_ID ITEM_ID`. The `--` delimiter keeps a leading hyphen in an item ID literal. In MCP, use `job_checklist_item_update` with `job_id`, `item_id`, `done`, the checklist’s `expected_revision` and an explicit `idempotency_key`. Use `job_checklist_replace` for an entire ordered plan, with both the job and checklist revisions. Checklist edits do not advance the job revision.

Update at a material milestone, changed plan, blocker, handoff or completion. There is no required update after each command, test or merge, and no extra end-of-turn ritual. Progress is not a live ticker: several updates an hour mean it is being used as a log. Complete a job when its outcome is achieved and record useful evidence and any actual unproven boundary. A worker's optional primary focus and pause remain separate from job status.
