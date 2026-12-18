# Current Job Reads

Resume an existing job with the latest `GET /api/v1/projects/{project_id}/jobs/{job_id}`, `fc jobs read JOB_ID`, or the MCP `job_read` tool. A successful read returns the complete current job, its brief and progress, remaining checklist and counts, and one bounded pending-note page for that exact job. Pending notes are previews; read a selected note for the full body. Continue a page with more results through the [notes list](notes.md) with the same `job_id`, `status=pending` and signed `cursor`. Omit worker, assignment-expansion, phase and kind filters. An explicit `job_id` replaces the default worker and assigned-job selection: project read authorization still applies, but the job need not be assigned to the acting worker.

The previous combined `/context` read is no longer available. Current progress replaces the old latest-checkpoint slot for ordinary resume. The [checkpoint archive](job-checkpoints.md) continues to provide explicit historical reads. Check the bound worker's [inbox](message-events.md), primary job and pause separately when relevant. The job read does not include an inbox snapshot, an event cursor, or worker-wide coordination, and separate read results do not share one atomic snapshot. Use the inbox snapshot and event tools for that boundary.

Job reads use stored current progress. Prepared imports can derive progress from their validated checkpoints while preserving the original archive and its attribution.

These reads do not acknowledge messages, consume notes, change the selected job or contact a provider.

## Live typed waits

Use the existing job edit with `expected_revision`, an explicit idempotency key,
and at most one `add_blocker` or `clear_blocker`. Do not combine either with a
`blocked_by` replacement. The supported new waits are:

- `{"kind":"job","job_id":"..."}`: an unfinished job in the same project.
- `{"kind":"person","worker_id":"...","text":"..."}`: an active worker plus the question or next action.
- `{"kind":"text","text":"..."}`: a plain-language wait without a separate owner.

Neither a PR merge nor CI wait can be created; those need a verified observation
source. Existing stored waits can still be read and explicitly cleared.

Fetch the exact wait ID with `GET .../jobs/{job_id}?include_blockers=true`,
`fc jobs read JOB_ID --include-blockers`, or MCP `job_read` with
`include_blockers:true`. No default response changes. A clear requires
`{"id":"blocker_...","reason":"..."}`. Clearing the final live wait resumes
a blocked job, never a parked one. Recording the same mutation key and request
after an uncertain response replays its original receipt; a different request
must use a new key.

A retained person or text wait can be cleared from a completed job without reopening it. Omit status from the clear request. The job stays completed, and dependent jobs are not interrupted. Other wait edits on a completed job still require a separate reopen.

CLI updates use `--add-blocker JSON` or `--clear-blocker ID --clear-reason TEXT`.
The legacy progress blocker note and full `blocked_by` list remain supported.

New waits and growing `blocked_by` replacements share a limit of 20 stored waits per job. Replacing `blocked_by` changes only job prerequisites, so retained non-job waits count toward that limit and remain unchanged. An older set above the limit can still be read or reduced; a same-size replacement is allowed if it independently meets the normal `blocked_by` validation rules. To make room for another wait, resolve an existing wait through the appropriate owner instead of dropping a still-needed prerequisite.

### Recovering waits across a release change

Use a compatible current service and client to inspect and clear typed waits.
An older writer may preserve a person or text wait without exposing its ID or
being able to resolve it. Replacing legacy job prerequisites does not clear
these waits. Do not run old and new writers concurrently or downgrade a
changed live database to clear them; use the [documented recovery
procedure](hosting.md#retained-catalog-cutover-prerequisite).

A compatible current read can show a retained mixed-version set above the
normal write limit. This is recovery only: it returns the complete bounded
set with stable IDs so an operator can explicitly clear waits with the current
revision. It does not raise the limit on adding new waits.
