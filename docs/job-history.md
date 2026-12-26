# A job's history

**In short:** everything that happened on a job, newest first, in one list. The website shows it on the job page under **History**.

`GET /api/v1/projects/{project_id}/jobs/{job_id}/log`, CLI `jobs log JOB_ID` and MCP `job_log_read` return one page (20 entries by default, 100 at most) and a cursor for older ones. Ordinary project read access is enough.

## Entries

Each entry has a `kind`, `created_at`, `worker_id` (who wrote it, or the agent FireController writes about), `user_name` when the user wrote it, `body`, `detail` and `evidence`. A text over 2,000 bytes is cut, with `truncated` set.

| `kind` | `body` | `detail` |
| --- | --- | --- |
| `created` | | When this history started, if the job is older |
| `update` | Where it's up to | What's next |
| `status` | `active`, `blocked`, `parked` or `completed` | |
| `assigned` | | The new assignee, or empty when nobody has it |
| `wait_added` | What it waits for | |
| `wait_cleared` | What it waited for | The answer, or how the wait ended |
| `question` | The [question to the user](job-questions.md) | The one step that waits, if not the whole job |
| `answer`, `question_reply` | What the user, or the agent, wrote | The question |
| `question_withdrawn` | Why | The question |
| `done_when` | The new ["Done when"](job-finish.md) | |
| `check_needed` | | |
| `check_dropped` | Why the check was switched off | |
| `dropped` | Which job replaced it, and the note | The [reason](job-finish.md#done-or-dropped) |
| `result` | What was delivered | How it was checked |
| `check_matches`, `check_differs` | Who checked and what they compared | `same_worker` when the [worker that built it](job-finish.md#the-check) checked it |
| `approved` | The [approved work](job-state.md#approved-work) left, or empty | |
| `quiet`, `unreachable`, `no_answer` | | See [quiet work](job-state.md#quiet-work) |

A status that only changed because a wait started or ended has no entry of its own.

## Where it is kept

The list is put together when it is read. Updates come from the progress archive and questions from their own tables, so jobs from before this history existed show those too. The rest is written to `job_log` and starts when that was introduced: earlier changes to state, assignee and waits are only in the exact [revision archive](job-state.md#explicit-history-reads). The history of an older job ends with a line saying so.

A job keeps its newest 500 `job_log` entries and its original "Done when". Updates follow [database retention](database-retention.md).

PR and CI results appear when the job waits for them. FireController doesn't otherwise link a PR to a job.
