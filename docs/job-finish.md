# How a job finishes

**In short:** a job says at the start when it is done. At the end it says what was delivered and how that was checked. A job can also ask for a check: then another worker has to confirm that the result matches "Done when" before the job can finish.

## Done when

`done_when` says what finished looks like, in use and not just merged, including any limits. It is set when the job is created, or added later. It can change, but not quietly: the job page says when it last changed and who changed it, and shows the original and the newest five versions.

## Result

`result` has two parts, written once at the end by the worker that finishes the job:

- `delivered`: what there is now that there wasn't before.
- `how_checked`: how the worker knows it works. It can be left out, and the job then shows "No check recorded".

Neither is required for an ordinary job, so a small fix still finishes in one edit. A job that finished without them says so. Reopening a finished job clears its result and check, and keeps "Done when".

## The check

`needs_check` is a switch for work where "done" is easy to get wrong, such as a feature with several parts. Small fixes don't need it. While it is on:

- `done_when` can't be empty (`409 done_when_required`).
- The job can't be completed directly (`409 result_required` or `409 check_required`). The builder records the result, then asks another worker to check it.
- The other worker compares the real thing with "Done when", including earlier versions, and records `check` with `matches` and a `note` of what they compared.
- `matches: true` completes the job. `matches: false` leaves it open and sends the note to the assignee.
- A new result needs a new check.

The worker that recorded the result can't check it, and neither can the worker the job was assigned to at that moment (`409 check_needs_other_worker`). The same workers can't switch the check off. Once a job has finished with a check, what was checked can't be edited unless the job is reopened (`409 job_checked`).

FireController knows workers, not chats. Two chats that act as the same worker count as one, so a project with a single worker can't pass a check. The user can't record a check on the website.

## Where it is

- **Website:** the job page shows the result, how it was checked, the check, and "Done when", above the brief.
- **API:** `POST /jobs` takes `done_when` and `needs_check`. `PATCH /jobs/{job_id}` also takes `result` and `check`. A job read includes `finish` when the request has the header `X-FC-Job-Finish: 1`; older clients refuse fields they don't know.
- **MCP:** the same fields on `jobs_create` and `job_update`; `job_read` returns `finish`.
- **CLI:** `--done-when` and `--needs-check true|false` on `jobs create` and `jobs update`; `--result`, `--how-checked`, `--check-matches true|false` and `--check-note` on `jobs update`.

`done_when`, `how_checked` and the check's note hold 2,000 bytes each, and `delivered` 4,096.
