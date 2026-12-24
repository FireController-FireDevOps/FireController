package core

// job_finish holds what a job agreed to deliver and how it ended. builder_id is
// the worker that recorded the result and holder_id the assignee at that moment:
// a check by either says so. approved_work is what the user said yes to and
// isn't finished, and approved_by the worker that wrote it down. A job without a
// row has recorded none of this. See docs/job-finish.md.
const jobFinishTableSQL = `CREATE TABLE job_finish (
 project_id TEXT NOT NULL,
 job_id TEXT NOT NULL,
 done_when TEXT NOT NULL,
 needs_check INTEGER NOT NULL CHECK(needs_check IN(0,1)),
 delivered TEXT NOT NULL,
 how_checked TEXT NOT NULL,
 builder_id TEXT NOT NULL,
 holder_id TEXT NOT NULL,
 result_at TEXT NOT NULL,
 check_state TEXT NOT NULL CHECK(check_state IN ('','matches','differs')),
 check_note TEXT NOT NULL,
 checker_id TEXT NOT NULL,
 check_at TEXT NOT NULL,
 approved_work TEXT NOT NULL,
 approved_by TEXT NOT NULL,
 PRIMARY KEY(project_id,job_id),
 CHECK(needs_check=0 OR done_when<>''),
 CHECK(check_state='' OR (delivered<>'' AND checker_id<>'')),
 FOREIGN KEY(project_id,job_id) REFERENCES jobs(project_id,id) ON DELETE CASCADE
)`

// job_log keeps the job's own dated entries, so a changed "Done when" or an
// overturned check stays visible after the current values move on.
const jobLogTableSQL = `CREATE TABLE job_log (
 sequence INTEGER PRIMARY KEY AUTOINCREMENT,
 project_id TEXT NOT NULL,
 job_id TEXT NOT NULL,
 job_revision INTEGER NOT NULL CHECK(job_revision>=1),
 kind TEXT NOT NULL,
 actor_id TEXT NOT NULL,
 worker_id TEXT NOT NULL,
 body TEXT NOT NULL,
 detail TEXT NOT NULL,
 created_at TEXT NOT NULL,
 FOREIGN KEY(project_id,job_id) REFERENCES jobs(project_id,id) ON DELETE CASCADE
)`

const jobLogJobIndexSQL = `CREATE INDEX job_log_job ON job_log(project_id,job_id,sequence)`

// JobLogSinceKey says when this database started job_log, if it had jobs before:
// their earlier status changes are not in their history.
const JobLogSinceKey = "job_log:since"
