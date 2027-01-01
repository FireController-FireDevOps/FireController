package jobblocker

// StandingWaitSQL is true when job j waits for something that settles without
// anyone remembering the job: another job, a PR, CI, a command, or a question the user has
// not answered yet. A note or a person's name on a parked job is not enough,
// because nobody is reminded of it.
const StandingWaitSQL = `(EXISTS(SELECT 1 FROM job_typed_blockers b WHERE b.project_id=j.project_id AND b.job_id=j.id AND b.kind IN ('job','pr_merged','ci','command','date','codex_usage','job_changed'))
	OR EXISTS(SELECT 1 FROM job_questions q WHERE q.project_id=j.project_id AND q.job_id=j.id AND q.state='open' AND q.blocker_id<>''))`

// LiveWaitSQL is true when job j has any recorded wait.
const LiveWaitSQL = `EXISTS(SELECT 1 FROM job_typed_blockers b WHERE b.project_id=j.project_id AND b.job_id=j.id)`

// QuietSinceSQL is when job j last moved, in Unix seconds, given its clock c.
const QuietSinceSQL = `max(coalesce(c.quiet_since_unix,0),unixepoch(j.created_at))`

// Keep QuietSinceSQL as the real movement time used in history. Only elapsed
// working time counts toward the timeout. The current interval includes its
// remaining time, so exclude active holds independently for overdue jobs.
const QuietDelaySQL = `coalesce((SELECT sum(h.until_unix-max(h.started_unix,` + QuietSinceSQL + `)) FROM job_usage_holds h
 WHERE h.project_id=j.project_id AND h.job_id=j.id AND h.until_unix>` + QuietSinceSQL + `),0)`
const HoldUntilSQL = `coalesce((SELECT max(h.until_unix) FROM job_usage_holds h WHERE h.project_id=j.project_id AND h.job_id=j.id),0)`
