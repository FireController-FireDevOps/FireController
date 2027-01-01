# Writing and maintaining jobs

Read when creating, substantially rewriting or cleaning up a job. Routine updates use the current fields and local help without reopening this guide.

## The example to follow

"Done when people can export from Safari and Firefox on the live site. Safari works. Next: fix the Firefox download in PR 42. Jo said not to email customers yet."

That is enough for a stranger to finish it. A normal two-hour job is about four short notes: start, two updates and the result.

## Give each fact one home

- **Title:** the outcome in a short, understandable phrase.
- **Done when (`done_when`):** what finished looks like, in use and not just merged, including any limits. Write it once, at the start. Every change stays visible, so change it only when what was agreed changed.
- **Needs a check (`needs_check`), optional:** switch it on for a feature with several parts, or when "done" was got wrong before. Leave it off for small fixes. A chat that didn't build it then compares the real thing with "Done when", and its earlier versions, and says in the note which chat checked. Never check what your own chat built, even though FireController allows it when chats share a worker. If the check no longer makes sense, switch it off with `check_off_reason`.
- **Asked by (`asked_by`):** the person who asked for the job, when one did, by a name from `people_list`. Questions on the job then go to them. Don't guess: leave it empty when you don't know.
- **Visitors (`show_visitors`):** whether people without a sign-in can see the job's title and What changed notes. Say false if they cover security, sign-ins, servers, backups or someone's own computer, otherwise true. Without an answer it stays hidden. Hide it later if the job turns private.
- **Approved work (`approved_work`):** what the user said yes to that isn't finished, in a line. Write it when you won't do it straight away, and always before parking a job with approved parts left. Shorten it as parts finish, and empty it before you finish the job. If the user says not now, that takes the approval back: empty it when you park the job, and write their reason in progress. Don't put your own ideas there.
- **Brief:** scope and constraints. Quote what the user asked for in their own words and say who said it. Don't replace it with your own design; keep that separate and say it is yours. Use useful Markdown headings and lists; ordinary prose needs no fixed template. Refer to existing authoritative workflow for reusable operating rules, retaining task-specific exceptions and the user's authority explicitly.
- **Progress summary:** where it's up to, in a line or two, not a cumulative log of commands, reviews or test runs. Include what already failed and choices you made alone. FireController keeps the [history](../../../docs/job-history.md).
- **Result (`result`):** once, at the end: what was delivered and how you checked it. For a feature or setting, say in `how_checked` where you saw it switched on and working in use. Keep the job open until then. For a small fix, omit `how_checked` if nobody checked. A job can't finish as done without it.
- **What changed (`what_changed`):** needed with the result. Pick the `size` as the people who use the project would see it:
  - `big`: they will use it or notice it. Add a short title and one to three plain sentences on what is different for them.
  - `small`: worth a line. Add just a title.
  - `none`: nothing to see, such as internal work, tests or a fix nobody met. Send it alone.
  - If unsure between two, take the smaller.
- **Dropped (`dropped`):** instead of a result, for work that won't be done. Pick `redundant`, `replaced` (with `replaced_by`, the job that takes over), `not_worth_it`, `not_needed` or `other` (with a `note`). Work that partly shipped is done, not dropped.
- **Next:** the immediate useful action, or the action after a named dependency/resumption. Refer to an existing checklist step instead of copying the plan.
- **Parked jobs** use `add_blocker` with `kind` and its target. Use `job` with `job_id` for a prerequisite or a batch's live verification job, `job_changed` with `job_id` and the last `since_revision` you read for any update, `pr_merged` with `pull_number`, `date` with `until` in UTC (e.g. `2027-01-31T12:00:00Z`), or `codex_usage` with the Codex `worker_id`. Use `person` with `worker_id` and `text`, or `text` alone with `text`, when someone must check manually. For an idea that should stay quiet use `{"kind":"idea"}` alone. A reminder asks you to review the job and leaves it parked.
- **Typed blocker:** a dependency that prevents the job from proceeding. Leave the list empty when nothing blocks the job. Add or clear a blocker by its structured fields rather than repeating the whole progress report.
- **Evidence:** pointers to native findings, changes, tests or documents supporting the record. Keep exact technical recovery information with the work that needs it.
- **Checklist, optional:** distinct unfinished steps worth checking off. It is not another copy of the brief.
- **Attached note, optional:** a distinct unresolved reminder or source record. Resolve a reminder when handled; substantial separate work becomes another job. Do not move every technical paragraph into notes merely to make the card shorter.

A shareable job summary is optional audience-facing prose with an independent publication boundary. `what_changed` on `job_update` (CLI `--what-changed`, `--what-changed-detail` and `--change-size`) writes it, and the website's What changed page shows it. Leave out IDs, commits, tests and review progress. When part of a longer job goes live, write its entry then, without waiting for the end.

**Coordinator:** with each release, look over the new entries (`job_changes_list`) and move the picks that are off: send the same title with only the other `size`. Delivery reads current progress for its overview; detailed instructions remain on the full job.

## Make the current position easy to understand

Prefer a complete plain-language thought over internal abbreviations and inventories. Technical names and IDs belong where necessary to act; do not remove exact recovery information or weaken constraints just to shorten text. Compact progress should explain what the detail means.

For a paused job:

- **Progress:** Work paused after local checks completed. Unpublished changes are saved.
- **Next:** When resumed, publish the prepared changes and continue outstanding review fixes.
- **Question for the user:** when only the user can decide or act, use `job_question_ask` / `jobs ask` on a job titled for the work. In one plain question that makes sense on its own, say what would change for them or what you need them to do. Leave out test codes and file paths. Give two to four options and your recommendation when the choices are clear. Name the one step that waits in `held_step`, don't take that step until the question is settled, and carry on with everything else. Use `whole_job` only when nothing else can move. The question goes to whoever asked for the job, else to everyone on the project. When only one person can decide, name them in `for_user`; being able to change the project doesn't mean someone may decide it. If they lose access or are away, use `send_to` to ask someone else who can decide. A picked option settles it. For a typed answer, accept it, ask again or withdraw with `job_question_update` / `jobs question`. Don't ask again what the user has answered.
- **What people answered:** `job_questions_list` / `jobs questions` lists every answer across the project, finished jobs included, with what was recommended. Filter it by person, job, time or state. Check it before asking something that may be settled, or when you take over.
- **Something to look at:** show a picture or a page you made on the job with `jobs file-add` / `job_file_add`, and pass its ID to the question it belongs to (`--attach` / `files`). For an approval, ask the question with options such as "Go ahead" and "Change it". Never include secrets. See [pictures and pages](https://github.com/FireController-FireDevOps/FireController/blob/main/docs/job-files.md).
- **Typed blocker:** waiting for another worker. Use a person blocker when they have an eligible project worker ID; otherwise use a text blocker. Send the question separately through an authorized channel.

The full job can retain a short, clearly labelled resume section identifying saved changes and remaining validation. Review findings and their exact decisions/fix proof remain in native review records rather than a duplicated review inventory in the brief.

## Keep current instructions current

Keep current scope, constraints and unresolved obligations in the brief, checklist or attached record, and link separately maintained detail. Never make someone open an old revision to understand the current job.

Use `jobs revision JOB_ID REVISION` / `job_revision_read` only for explicit historical comparison or provenance; `jobs history` / `job_history` discovers unknown revisions. Historical evidence does not revive superseded instructions or approval gates. Replace outdated current progress and brief text: prior versions are subject to [database retention](../../../docs/database-retention.md). Exact lookups can return `not_found` after the configured horizon has passed and at least 20 newer revisions exist. Keep evidence that needs to outlast job history in the appropriate authoritative record.

## Fold in new directions, don't append them

When the user changes how a job is done, edit the brief so it reads as the current rules: change the rule the direction affects, and delete what it supersedes. Do not append dated "OWNER DECISION" or "DIRECT DIRECTION" paragraphs; history already keeps who said what and when. Remove a hold once it is lifted, an approval once it is used, and a temporary rule once its end condition passes. If a rule is still worth its provenance, one short clause (for example "the user, 9 Dec") is enough.

Put each direction where it belongs:

- A rule for how this job is always done: the brief.
- A rule for how this worker works on every job: the worker's role brief (`worker_role_replace`), not each job.
- A one-off for one PR, finding or deadline (an extra round, an over-cap exception, a split): the job or note that owns that piece of work, resolved when used.

## Spawn a job for new work

Create a separate job, added as a `job` blocker where it gates this one, when new work has its own outcome and its own end: a design, a split, an investigation, a fix outside this job's scope, or anything another worker should own. Keep the original job's brief at its standing scope and put the new job's id in progress while it matters. A long-running or standing job grows only its current position, never a list of every task it has touched. If the brief or progress keeps needing new sections, that is the signal to spawn.

## Edit only what changed

`job_update` takes a partial `progress` object with optional `summary`, `next` and `evidence`. CLI `--progress` writes summary; omitted fields stay unchanged. Explicit empty values clear old next/evidence. For typed waits, use `add_blocker` or `clear_blocker` (CLI `--add-blocker` or `--clear-blocker`), not the progress object. To sleep until a command ends, add `{"kind":"command","command_id":"ID","wait_seconds":7200,"text":"what is running"}` with the ID your command runner gave you. Use current revisions and retain the exact request/key if its result is unknown.

For one checklist completion/reopen, use `jobs checklist-item JOB_ID ITEM_ID --done true|false --expect-checklist-revision N --key KEY` / `job_checklist_item_update`. For a checklist item ID that starts with `-`, put the flags before `--` and pass both IDs after it: `jobs checklist-item --done true|false --expect-checklist-revision N --key KEY -- JOB_ID ITEM_ID`. The checklist revision and remaining item IDs are in the job read; full replacement is for restructuring. Checklist edits do not advance the job revision.

Update at a material milestone, changed plan, blocker, handoff or completion. There is no required update after each command, test or merge, and no extra end-of-turn ritual. Close a job when "Done when" is met and the work is live, with its result and anything not proven. If the code is finished but not live yet, keep the job open and say in `next` what it waits for. A worker's optional primary focus and pause remain separate from job status.
