package core

// Users are people. They are separate from workers, which are always agents, so
// the database still refuses a job for a person. See docs/job-questions.md.
const usersTableSQL = `CREATE TABLE users (
 id TEXT PRIMARY KEY,
 name TEXT NOT NULL CHECK(length(CAST(name AS BLOB)) BETWEEN 1 AND 80),
 created_at TEXT NOT NULL,
 actor_id TEXT NOT NULL
)`

// A person can sign in with several credentials; each login is linked by hand.
const userLoginsTableSQL = `CREATE TABLE user_logins (
 principal_id TEXT PRIMARY KEY REFERENCES credentials(principal_id),
 user_id TEXT NOT NULL REFERENCES users(id),
 linked_at TEXT NOT NULL
)`

// The one user a project's job questions go to.
const projectUsersTableSQL = `CREATE TABLE project_users (
 project_id TEXT PRIMARY KEY REFERENCES projects(id),
 user_id TEXT NOT NULL REFERENCES users(id),
 set_at TEXT NOT NULL,
 actor_id TEXT NOT NULL
)`

// held_step names the one step that waits; it is empty when the whole job
// waits, and blocker_id is then the job's linked wait.
const jobQuestionsTableSQL = `CREATE TABLE job_questions (
 project_id TEXT NOT NULL,
 id TEXT NOT NULL,
 job_id TEXT NOT NULL,
 worker_id TEXT NOT NULL,
 actor_id TEXT NOT NULL,
 user_id TEXT NOT NULL REFERENCES users(id),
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
	jobQuestionsJobIndexSQL  = `CREATE INDEX job_questions_job ON job_questions(project_id,job_id,created_at)`
	jobQuestionsUserIndexSQL = `CREATE INDEX job_questions_user ON job_questions(user_id,state,updated_at)`
)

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

// JobQuestionsStep upgrades jobs v17 to v18. Remove it after it is live.
var JobQuestionsStep = []string{
	usersTableSQL, userLoginsTableSQL, projectUsersTableSQL,
	jobQuestionsTableSQL, jobQuestionsJobIndexSQL, jobQuestionsUserIndexSQL,
	jobQuestionRepliesTableSQL, jobQuestionRepliesIndexSQL,
}
