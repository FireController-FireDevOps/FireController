package core

const JobTypedBlockersSQL = `CREATE TABLE job_typed_blockers (
 project_id TEXT NOT NULL,
 job_id TEXT NOT NULL,
 id TEXT NOT NULL,
 kind TEXT NOT NULL CHECK(kind IN ('job','pr_merged','ci','person','text','command','date','codex_usage','idea','job_changed')),
 target_job TEXT NOT NULL DEFAULT '',
 target_pull INTEGER NOT NULL DEFAULT 0,
 target_worker TEXT NOT NULL DEFAULT '',
 target_repository INTEGER NOT NULL DEFAULT 0,
 detail TEXT NOT NULL DEFAULT '',
 target_command TEXT NOT NULL DEFAULT '',
 target_host TEXT NOT NULL DEFAULT '',
 deadline_unix INTEGER NOT NULL DEFAULT 0 CHECK((kind IN ('command','date'))=(deadline_unix>0)),
 since_revision INTEGER NOT NULL DEFAULT 0 CHECK((kind='job_changed')=(since_revision>0)),
 PRIMARY KEY(project_id,job_id,id),
 UNIQUE(project_id,job_id,kind,target_job,target_pull,target_worker,target_repository,detail,target_command),
 FOREIGN KEY(project_id,job_id) REFERENCES jobs(project_id,id) ON DELETE CASCADE
)`

const JobTypedBlockerTargetsSQL = `CREATE INDEX job_typed_blocker_targets ON job_typed_blockers(project_id,kind,target_job,target_repository,target_pull,job_id,id)`

const JobCommandWaitsSQL = `CREATE INDEX job_command_waits ON job_typed_blockers(deadline_unix,project_id,job_id,id) WHERE kind IN ('command','date','job_changed','codex_usage')`

// CommandWaitsStep adds waits for a command. SQLite can't change a CHECK, so the
// small table is rebuilt. It is the upgrade to the newest jobs version; remove it
// after it is live.
var CommandWaitsStep = []string{
	`CREATE TEMP TABLE job_typed_blockers_old AS SELECT project_id,job_id,id,kind,target_job,target_pull,target_worker,target_repository,detail FROM main.job_typed_blockers`,
	`DROP TABLE main.job_typed_blockers`,
	JobTypedBlockersSQL,
	JobTypedBlockerTargetsSQL,
	JobCommandWaitsSQL,
	`INSERT INTO main.job_typed_blockers(project_id,job_id,id,kind,target_job,target_pull,target_worker,target_repository,detail)
	SELECT project_id,job_id,id,kind,target_job,target_pull,target_worker,target_repository,detail FROM temp.job_typed_blockers_old`,
	`DROP TABLE temp.job_typed_blockers_old`,
}

// A parked job with no entry here predates the reminder or is waiting for
// another event. Keep the receipt until a new wait or a change of status.
const ParkedNoticesSQL = `CREATE TABLE IF NOT EXISTS job_parked_notices (
 project_id TEXT NOT NULL,
 job_id TEXT NOT NULL,
 reason TEXT NOT NULL,
 due_unix INTEGER NOT NULL,
 PRIMARY KEY(project_id,job_id),
 FOREIGN KEY(project_id,job_id) REFERENCES jobs(project_id,id) ON DELETE CASCADE
)`

// ParkedWaitsStep upgrades jobs v28 to v29. Only live blockers need copying
// to extend the two CHECK constraints. No change to history or waiting commands.
var ParkedWaitsStep = []string{
	`CREATE TEMP TABLE job_blockers_v28 AS SELECT project_id,job_id,id,kind,target_job,target_pull,target_worker,target_repository,detail,target_command,target_host,deadline_unix FROM main.job_typed_blockers`,
	`DROP TABLE main.job_typed_blockers`,
	JobTypedBlockersSQL, JobTypedBlockerTargetsSQL, JobCommandWaitsSQL,
	`INSERT INTO main.job_typed_blockers(project_id,job_id,id,kind,target_job,target_pull,target_worker,target_repository,detail,target_command,target_host,deadline_unix) SELECT * FROM temp.job_blockers_v28`,
	`DROP TABLE temp.job_blockers_v28`,
	ParkedNoticesSQL,
}

const JobWaitClockSQL = `CREATE TABLE job_wait_clocks (
 project_id TEXT NOT NULL,
 job_id TEXT NOT NULL,
 quiet_since_unix INTEGER NOT NULL DEFAULT 0,
 quiet_timeout_seconds INTEGER NOT NULL DEFAULT 0 CHECK(quiet_timeout_seconds>=0),
 PRIMARY KEY(project_id,job_id),
 FOREIGN KEY(project_id,job_id) REFERENCES jobs(project_id,id) ON DELETE CASCADE
)`

// One interval per interruption, shared by the job's clocks. The end is
// provisional until the helper confirms recovery or its evidence expires.
const JobUsageHoldsSQL = `CREATE TABLE IF NOT EXISTS job_usage_holds (
 project_id TEXT NOT NULL,
 job_id TEXT NOT NULL,
 started_unix INTEGER NOT NULL,
 until_unix INTEGER NOT NULL CHECK(until_unix>=started_unix),
 PRIMARY KEY(project_id,job_id,started_unix),
 FOREIGN KEY(project_id,job_id) REFERENCES jobs(project_id,id) ON DELETE CASCADE
)`

const WorkerStartupSQL = `CREATE TABLE worker_startup_receipts (
 project_id TEXT NOT NULL,
 launch_id TEXT NOT NULL,
 launcher_worker_id TEXT NOT NULL DEFAULT '',
 deadline_unix INTEGER NOT NULL,
 received_unix INTEGER NOT NULL DEFAULT 0,
 PRIMARY KEY(project_id,launch_id),
 FOREIGN KEY(project_id,launch_id) REFERENCES worker_launches(project_id,id) ON DELETE CASCADE
)`

const WorkerStartupDueSQL = `CREATE INDEX worker_startup_due ON worker_startup_receipts(deadline_unix,project_id,launch_id) WHERE received_unix=0`
