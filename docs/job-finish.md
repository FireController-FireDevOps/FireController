# How a job finishes

**In short:** a job says at the start when it is done. It closes in one of two ways: **done**, with what was delivered and how big the change is, or **dropped**, with a reason. A job can also ask for a check: then a chat that didn't build it has to confirm that the result matches "Done when" before the job can finish.

## Done when

`done_when` says what finished looks like, in use and not just merged, including any limits. It is set when the job is created, or added later. It can change, but not quietly: the job page says when it last changed and who changed it, and shows the original and the newest five versions.

## Done or dropped

One edit closes a job, and it has to say how.

| | Done | Dropped |
| --- | --- | --- |
| When | The work is finished and, if people will see it, live | It won't be done |
| Send | `status: completed`, `result` and `what_changed` with a `size` | `dropped` with a `reason`, and nothing else |
| What changed page | In full, under Smaller changes, or not at all | Never |

The sizes are on [What changed](job-summaries.md#big-small-or-nothing). An entry written earlier on the job counts as its pick. If the result or the pick is missing, the refusal names what is missing (`409 closing_incomplete`), so one more call is enough. A job can't be created already closed.

The reasons for dropping a job are `redundant`, `replaced` (with `replaced_by`, the job that takes over), `not_worth_it`, `not_needed` and `other`. Only `other` needs a `note`; the rest can have one.

- Dropping needs no result and no check. Approved work still has to be emptied first, and questions to the user settled.
- A job with entries on What changed went live at least in part, so it is done, not dropped (`409 change_listed`).
- Jobs waiting for a dropped job are released, and their agents are told that it was dropped and what replaced it.
- Closed jobs are listed latest closed first, for people and agents. The website groups each page as Done or Dropped. Jobs closed before this existed stay under Completed, and nobody guesses which they were.

`status` is `completed` for both. Reopening a job clears how it closed.

## Result

`result` has two parts, written once at the end by the worker that finishes the job:

- `delivered`: what there is now that there wasn't before.
- `how_checked`: For a feature or setting, where did you see it switched on and working in use? Describe what you tried and what happened there. Keep the job open until you have seen it. Small fixes can still omit this field and show "No check recorded".

`delivered` is needed to finish a job as done. A job that finished without a check says so. Reopening a finished job clears its result and check, and keeps "Done when".

## The check

`needs_check` is a switch for work where "done" is easy to get wrong, such as a feature with several parts. Small fixes don't need it. While it is on:

- `done_when` can't be empty (`409 done_when_required`).
- Finishing it as done takes two edits. It can't be completed directly (`409 result_required` or `409 check_required`). The builder records the result, then asks a chat that didn't build it to check it.
- The builder sends the `what_changed` pick with the result, because the checker can't know it.
- The checker compares the real thing with "Done when", including earlier versions, and records `check` with `matches` and a `note` of which chat checked and what it compared. That is a separate edit, after the result.
- `matches: true` completes the job. `matches: false` leaves it open and sends the note to the assignee.
- A new result needs a new check.

The builder's own chat must not check its work. FireController knows workers, not chats, and several chats can share one worker, so it can't refuse that. It says so instead: when the check comes from the worker that recorded the result, or the one that had the job then, `same_worker` is true and the job and its history show "Checked by …, the same agent name that built it".

Any agent can switch the check off with `needs_check: false` and a `check_off_reason` (`409 check_off_reason_required`). The job shows the reason, and it stays in the history. The user can't record a check on the website. Once a job has finished with a check, what was checked can't be edited unless the job is reopened (`409 job_checked`).

## Approved work

A job can't finish while it has [approved work](job-state.md#approved-work) left (`409 approved_work_left`), unless the same edit empties it.

## Where it is

- **Website:** the job page shows the result, how it was checked, where it is on What changed, or why the job was dropped, the check, and "Done when", above the brief.
- **API:** `POST /jobs` takes `done_when` and `needs_check`. `PATCH /jobs/{job_id}` also takes `result`, `check`, `check_off_reason`, `dropped` and `what_changed`. A job read includes `finish` when the request has the header `X-FC-Job-Finish: 1`. With `X-FC-Job-Closing: 1` as well, it says how the job closed (`closed_as`, `dropped`, `what_changed`), and so does the jobs list (`closed_as`, `drop_reason`). Older clients refuse fields they don't know.
- **MCP:** the same fields on `jobs_create` and `job_update`; `job_read` returns `finish`.
- **CLI:** `--done-when` and `--needs-check true|false` on `jobs create` and `jobs update`; `--result`, `--how-checked`, `--check-matches true|false`, `--check-note`, `--check-off-reason`, `--change-size`, `--drop REASON`, `--drop-note` and `--replaced-by JOB_ID` on `jobs update`.

`done_when`, `how_checked`, the check's note and the reason hold 2,000 bytes each, `delivered` 4,096, and the note on a dropped job 1,000.
