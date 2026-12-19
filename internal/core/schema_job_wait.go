package core

const JobTypedBlockersSQL = `CREATE TABLE job_typed_blockers (
 project_id TEXT NOT NULL,
 job_id TEXT NOT NULL,
 id TEXT NOT NULL,
 kind TEXT NOT NULL CHECK(kind IN ('job','pr_merged','ci','person','text')),
 target_job TEXT NOT NULL DEFAULT '',
 target_pull INTEGER NOT NULL DEFAULT 0,
 target_worker TEXT NOT NULL DEFAULT '',
 target_repository INTEGER NOT NULL DEFAULT 0,
 detail TEXT NOT NULL DEFAULT '',
 PRIMARY KEY(project_id,job_id,id),
 UNIQUE(project_id,job_id,kind,target_job,target_pull,target_worker,target_repository,detail),
 FOREIGN KEY(project_id,job_id) REFERENCES jobs(project_id,id) ON DELETE CASCADE
)`

const JobTypedBlockerTargetsSQL = `CREATE INDEX job_typed_blocker_targets ON job_typed_blockers(project_id,kind,target_job,target_repository,target_pull,job_id,id)`

const JobWaitClockSQL = `CREATE TABLE job_wait_clocks (
 project_id TEXT NOT NULL,
 job_id TEXT NOT NULL,
 quiet_since_unix INTEGER NOT NULL DEFAULT 0,
 quiet_timeout_seconds INTEGER NOT NULL DEFAULT 0 CHECK(quiet_timeout_seconds>=0),
 PRIMARY KEY(project_id,job_id),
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
