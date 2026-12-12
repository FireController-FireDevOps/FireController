# Current Job Reads

Resume an existing job with the latest `GET /api/v1/projects/{project_id}/jobs/{job_id}`, `fc jobs read JOB_ID`, or the MCP `job_read` tool. A successful read returns the complete current job, its brief and progress, remaining checklist and counts, and one bounded pending-note page for that exact job. Pending notes are previews; read a selected note for the full body. Continue a page with more results through the [notes list](notes.md) with the same `job_id`, `status=pending` and signed `cursor`. Omit worker, assignment-expansion, phase and kind filters. An explicit `job_id` replaces the default worker and assigned-job selection: project read authorization still applies, but the job need not be assigned to the acting worker.

The previous combined `/context` read is no longer available. Current progress replaces the old latest-checkpoint slot for ordinary resume. The [checkpoint archive](job-checkpoints.md) continues to provide explicit historical reads. Check the bound worker's [inbox](message-events.md), primary job and pause separately when relevant. The job read does not include an inbox snapshot, an event cursor, or worker-wide coordination, and separate read results do not share one atomic snapshot. Use the inbox snapshot and event tools for that boundary.

Job reads use stored current progress. Prepared imports can derive progress from their validated checkpoints while preserving the original archive and its attribution.

These reads do not acknowledge messages, consume notes, change the selected job or contact a provider.
