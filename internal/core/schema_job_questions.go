package core

// Users are people. They are separate from workers, which are always agents, so
// the database still refuses a job for a person. See docs/job-questions.md.
const usersTableSQL = `CREATE TABLE users (
 id TEXT PRIMARY KEY,
 name TEXT NOT NULL CHECK(length(CAST(name AS BLOB)) BETWEEN 1 AND 80),
 created_at TEXT NOT NULL,
 actor_id TEXT NOT NULL
)`

// Each login is one person. See EnsureLoginUser for when the profile is made.
const userLoginsTableSQL = `CREATE TABLE user_logins (
 principal_id TEXT PRIMARY KEY REFERENCES credentials(principal_id),
 user_id TEXT NOT NULL REFERENCES users(id),
 linked_at TEXT NOT NULL
)`

// held_step names the one step that waits; it is empty when the whole job
// waits, and blocker_id is then the job's linked wait. user_id is who the question
// is for, and NULL is everyone on the project. taken_by is the person who
// answered first: from then on the question is theirs. away is 1 once the agents
// were told that its person can no longer change the project.
const jobQuestionsTableSQL = `CREATE TABLE job_questions (
 project_id TEXT NOT NULL,
 id TEXT NOT NULL,
 job_id TEXT NOT NULL,
 worker_id TEXT NOT NULL,
 actor_id TEXT NOT NULL,
 user_id TEXT REFERENCES users(id),
 taken_by TEXT REFERENCES users(id),
 away INTEGER NOT NULL DEFAULT 0 CHECK(away IN(0,1)),
 question TEXT NOT NULL,
 detail TEXT NOT NULL,
 options_json TEXT NOT NULL,
 recommended TEXT NOT NULL,
 held_step TEXT NOT NULL,
 blocker_id TEXT NOT NULL CHECK((blocker_id='')<>(held_step='')),
 state TEXT NOT NULL CHECK(state IN ('open','replied','answered','withdrawn')),
 withdraw_reason TEXT NOT NULL DEFAULT '',
 revision INTEGER NOT NULL CHECK(revision>=1),
 created_at TEXT NOT NULL,
 updated_at TEXT NOT NULL,
 PRIMARY KEY(project_id,id),
 FOREIGN KEY(project_id,job_id) REFERENCES jobs(project_id,id) ON DELETE CASCADE,
 FOREIGN KEY(project_id,worker_id) REFERENCES workers(project_id,id)
)`

const (
	jobQuestionsJobIndexSQL   = `CREATE INDEX job_questions_job ON job_questions(project_id,job_id,created_at)`
	jobQuestionsStateIndexSQL = `CREATE INDEX job_questions_state ON job_questions(project_id,state,updated_at)`
)

// Who asked for a job, as an agent recorded it. A job without a row has nobody
// recorded: it is never worked out from older data.
const jobRequestersTableSQL = `CREATE TABLE job_requesters (
 project_id TEXT NOT NULL,
 job_id TEXT NOT NULL,
 user_id TEXT NOT NULL REFERENCES users(id),
 worker_id TEXT NOT NULL,
 actor_id TEXT NOT NULL,
 set_at TEXT NOT NULL,
 PRIMARY KEY(project_id,job_id),
 FOREIGN KEY(project_id,job_id) REFERENCES jobs(project_id,id) ON DELETE CASCADE
)`

// The jobs that signed-out visitors may see. A job without a row is hidden, so
// one that nobody decided about never shows. See docs/public-site.md.
const jobVisitorsTableSQL = `CREATE TABLE job_visitors (
 project_id TEXT NOT NULL,
 job_id TEXT NOT NULL,
 PRIMARY KEY(project_id,job_id),
 FOREIGN KEY(project_id,job_id) REFERENCES jobs(project_id,id) ON DELETE CASCADE
) WITHOUT ROWID`

// JobVisitorsStep upgrades jobs v27 to v28. Where visitors could already see jobs
// or their notes, each job keeps what they saw, when the public page's settings
// listed the hidden ones. In every other project all jobs start hidden, so
// opening it later shows nothing that nobody decided about. Remove it after it
// is live.
var JobVisitorsStep = []string{
	jobVisitorsTableSQL,
	`INSERT INTO job_visitors(project_id,job_id) SELECT j.project_id,j.id FROM jobs j JOIN project_publications p ON p.project_id=j.project_id
	 WHERE p.enabled=1 AND coalesce(json_extract(p.manifest_json,'$.visitors.jobs'),json_extract(p.manifest_json,'$.visitors.workers'),json_extract(p.manifest_json,'$.visitors.changes'),0)
	 AND NOT EXISTS(SELECT 1 FROM json_each(p.manifest_json,'$.visitors.hidden_jobs') h WHERE h.value=j.id)`,
	`UPDATE project_publications SET manifest_json=json_remove(manifest_json,'$.visitors.hidden_jobs') WHERE json_type(manifest_json,'$.visitors.hidden_jobs') IS NOT NULL`,
	`UPDATE project_publications SET manifest_json=json_remove(manifest_json,'$.visitors') WHERE json_extract(manifest_json,'$.visitors')='{}'`,
}

// A user's reply with an empty message_id has not reached an agent yet: the
// job had no assignee who could be sent it. The next assignee gets it.
const jobQuestionRepliesTableSQL = `CREATE TABLE job_question_replies (
 sequence INTEGER PRIMARY KEY AUTOINCREMENT,
 project_id TEXT NOT NULL,
 question_id TEXT NOT NULL,
 writer TEXT NOT NULL CHECK(writer IN ('user','worker')),
 user_id TEXT NOT NULL,
 worker_id TEXT NOT NULL,
 actor_id TEXT NOT NULL,
 body TEXT NOT NULL,
 message_id TEXT NOT NULL,
 created_at TEXT NOT NULL,
 CHECK((writer='user' AND user_id<>'' AND worker_id='') OR (writer='worker' AND user_id='' AND worker_id<>'')),
 FOREIGN KEY(project_id,question_id) REFERENCES job_questions(project_id,id) ON DELETE CASCADE
)`

const jobQuestionRepliesIndexSQL = `CREATE INDEX job_question_replies_question ON job_question_replies(project_id,question_id,sequence)`

// PeopleStep upgrades jobs v22 to v23: everyone who signs in has their own
// inbox, so the one person per project goes. The question tables are rebuilt,
// children first, because SQLite can't make user_id optional in place.
//
// Logins joined with "I'm NAME" were never checked, so each login after a
// person's first becomes a person of its own again, with the replies it wrote.
// Nobody keeps a name that somebody else has, or "everyone": they get the first
// free number after it. An unsettled question went to
// whoever had claimed the project, not to someone an agent named, so it is now
// for everyone, or stays with the person who already answered it. Remove it after
// it is live.
var PeopleStep = []string{
	`CREATE TEMP TABLE split_logins AS SELECT l.principal_id,'user_'||lower(hex(randomblob(16))) AS user_id,
	 u.name FROM user_logins l JOIN users u ON u.id=l.user_id
	 WHERE EXISTS(SELECT 1 FROM user_logins f WHERE f.user_id=l.user_id AND (f.linked_at<l.linked_at OR f.linked_at=l.linked_at AND f.rowid<l.rowid)) ORDER BY l.linked_at,l.rowid`,
	`INSERT INTO users(id,name,created_at,actor_id) SELECT user_id,name,strftime('%Y-%m-%dT%H:%M:%fZ','now'),principal_id FROM split_logins ORDER BY rowid`,
	`UPDATE user_logins SET user_id=(SELECT s.user_id FROM split_logins s WHERE s.principal_id=user_logins.principal_id) WHERE principal_id IN (SELECT principal_id FROM split_logins)`,
	`UPDATE user_devices SET user_id=(SELECT s.user_id FROM split_logins s WHERE s.principal_id=user_devices.principal_id) WHERE principal_id IN (SELECT principal_id FROM split_logins)`,
	`DROP TABLE split_logins`,
	// Index the original names and stop scanning suffixes for each base as
	// soon as that base has enough free ones. Each occupied name can block
	// at most one candidate across all bases (the final decimal suffix).
	`CREATE TEMP TABLE occupied_names(name TEXT PRIMARY KEY) WITHOUT ROWID`,
	`INSERT INTO occupied_names SELECT DISTINCT lower(name) FROM users`,
	`CREATE TEMP TABLE new_names(id TEXT PRIMARY KEY,name TEXT NOT NULL) WITHOUT ROWID`,
	`INSERT INTO new_names WITH RECURSIVE
	 ranked AS (SELECT id,rowid AS place,name,row_number() OVER (PARTITION BY lower(name) ORDER BY rowid) AS n FROM users),
	 again AS (SELECT id,place,CASE WHEN length(CAST(name AS BLOB))<=72 THEN name ELSE rtrim(substr(name,1,18)) END AS base FROM ranked WHERE n>1 OR lower(name)='everyone'),
	 placed AS (SELECT id,base,row_number() OVER (PARTITION BY lower(base) ORDER BY place) AS k FROM again),
	 wanted AS (SELECT lower(base) AS base,count(*) AS needed FROM again GROUP BY lower(base)),
	 candidates(base,needed,n,k,available) AS (
	  SELECT base,needed,1,0,0 FROM wanted
	  UNION ALL
	  SELECT c.base,c.needed,c.n+1,c.k+(o.name IS NULL),o.name IS NULL
	  FROM candidates c LEFT JOIN occupied_names o ON o.name=c.base||' '||(c.n+1)
	  WHERE c.k<c.needed
	 )
	 SELECT p.id,p.base||' '||f.n FROM placed p JOIN candidates f ON f.base=lower(p.base) AND f.k=p.k AND f.available=1`,
	`UPDATE users SET name=(SELECT n.name FROM new_names n WHERE n.id=users.id) WHERE id IN (SELECT id FROM new_names)`,
	`DROP TABLE new_names`, `DROP TABLE occupied_names`,
	`CREATE TEMP TABLE old_questions AS SELECT * FROM job_questions`,
	`CREATE TEMP TABLE old_replies AS SELECT * FROM job_question_replies`,
	`CREATE TEMP TABLE old_pushes AS SELECT * FROM question_pushes`,
	`DROP TABLE question_pushes`, `DROP TABLE job_question_replies`, `DROP TABLE job_questions`, `DROP TABLE project_users`,
	jobQuestionsTableSQL, jobQuestionsJobIndexSQL, jobQuestionsStateIndexSQL,
	jobQuestionRepliesTableSQL, jobQuestionRepliesIndexSQL,
	questionPushesTableSQL, questionPushesDueIndexSQL, questionPushesDeviceIndexSQL,
	jobRequestersTableSQL,
	`INSERT INTO job_questions(project_id,id,job_id,worker_id,actor_id,user_id,taken_by,question,detail,options_json,recommended,held_step,blocker_id,state,withdraw_reason,revision,created_at,updated_at)
	 SELECT q.project_id,q.id,q.job_id,q.worker_id,q.actor_id,CASE WHEN q.state IN ('open','replied') THEN NULL ELSE q.user_id END,
	 (SELECT coalesce((SELECT l.user_id FROM user_logins l WHERE l.principal_id=r.actor_id),r.user_id) FROM old_replies r WHERE r.project_id=q.project_id AND r.question_id=q.id AND r.writer='user' ORDER BY r.sequence ASC LIMIT 1),
	 q.question,q.detail,q.options_json,q.recommended,q.held_step,q.blocker_id,q.state,q.withdraw_reason,q.revision,q.created_at,q.updated_at FROM old_questions q`,
	`INSERT INTO job_question_replies(sequence,project_id,question_id,writer,user_id,worker_id,actor_id,body,message_id,created_at)
	 SELECT sequence,project_id,question_id,writer,CASE writer WHEN 'user' THEN coalesce((SELECT l.user_id FROM user_logins l WHERE l.principal_id=actor_id),user_id) ELSE '' END,worker_id,actor_id,body,message_id,created_at FROM old_replies`,
	`INSERT INTO question_pushes(project_id,question_id,device_id,attempts,due_at,created_at) SELECT project_id,question_id,device_id,attempts,due_at,created_at FROM old_pushes`,
	`DROP TABLE old_questions`, `DROP TABLE old_replies`, `DROP TABLE old_pushes`,
}
