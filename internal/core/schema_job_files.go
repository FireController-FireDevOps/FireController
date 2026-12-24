package core

// A picture or web page an agent put on a job, for people to look at. It is kept
// with its job, and on the question it was asked with when question_id is set.
// body is last, so reading the other columns never loads it. See docs/job-files.md.
const jobFilesTableSQL = `CREATE TABLE job_files (
 project_id TEXT NOT NULL,
 job_id TEXT NOT NULL,
 id TEXT NOT NULL,
 question_id TEXT,
 worker_id TEXT NOT NULL,
 actor_id TEXT NOT NULL,
 kind TEXT NOT NULL CHECK(kind IN ('picture','page')),
 media_type TEXT NOT NULL,
 caption TEXT NOT NULL CHECK(caption<>''),
 width INTEGER NOT NULL,
 height INTEGER NOT NULL,
 size INTEGER NOT NULL CHECK(size>0),
 created_at TEXT NOT NULL,
 body BLOB NOT NULL,
 PRIMARY KEY(project_id,job_id,id),
 FOREIGN KEY(project_id,job_id) REFERENCES jobs(project_id,id) ON DELETE CASCADE,
 FOREIGN KEY(project_id,question_id) REFERENCES job_questions(project_id,id) ON DELETE CASCADE
)`

// JobFilesStep upgrades jobs v25 to v26. Remove it after it is live.
var JobFilesStep = []string{jobFilesTableSQL}
