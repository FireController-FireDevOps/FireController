package core

import (
	"database/sql"
	"testing"
)

// Jobs v22 stored one person per project, so two logins could write replies as
// the same user. The v23 migration splits those logins while preserving both
// replies and assigning the question to its first actual answerer.
func TestPeopleStepKeepsFirstAnswererAfterSplittingLogins(t *testing.T) {
	ctx := t.Context()
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	conn, err := db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	exec := func(statement string, args ...any) {
		t.Helper()
		if _, err := conn.ExecContext(ctx, statement, args...); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	for _, statement := range []string{
		`PRAGMA foreign_keys=ON`,
		`CREATE TABLE projects (id TEXT PRIMARY KEY)`,
		`CREATE TABLE credentials (principal_id TEXT PRIMARY KEY)`,
		`CREATE TABLE jobs (project_id TEXT NOT NULL,id TEXT NOT NULL,PRIMARY KEY(project_id,id))`,
		`CREATE TABLE workers (project_id TEXT NOT NULL,id TEXT NOT NULL,PRIMARY KEY(project_id,id))`,
		usersTableSQL, userLoginsTableSQL, userDevicesTableSQL,
		// What jobs v22 had where v23 differs, as in the owning jobs migration test.
		`CREATE TABLE project_users (project_id TEXT PRIMARY KEY REFERENCES projects(id),user_id TEXT NOT NULL REFERENCES users(id),set_at TEXT NOT NULL,actor_id TEXT NOT NULL)`,
		`CREATE TABLE job_questions (project_id TEXT NOT NULL,id TEXT NOT NULL,job_id TEXT NOT NULL,worker_id TEXT NOT NULL,actor_id TEXT NOT NULL,user_id TEXT NOT NULL REFERENCES users(id),
		 question TEXT NOT NULL,detail TEXT NOT NULL,options_json TEXT NOT NULL,recommended TEXT NOT NULL,held_step TEXT NOT NULL,blocker_id TEXT NOT NULL,state TEXT NOT NULL,
		 withdraw_reason TEXT NOT NULL DEFAULT '',revision INTEGER NOT NULL,created_at TEXT NOT NULL,updated_at TEXT NOT NULL,PRIMARY KEY(project_id,id))`,
		jobQuestionRepliesTableSQL, questionPushesTableSQL,
		`INSERT INTO projects VALUES('project')`,
		`INSERT INTO credentials VALUES('first_login'),('split_login')`,
		`INSERT INTO jobs VALUES('project','job')`,
		`INSERT INTO workers VALUES('project','worker')`,
		`INSERT INTO users VALUES('shared_user','Sam','2026-12-22T00:00:00Z','first_login')`,
		`INSERT INTO user_logins VALUES('first_login','shared_user','2026-12-22T00:00:00Z'),('split_login','shared_user','2026-12-22T01:00:00Z')`,
		`INSERT INTO project_users VALUES('project','shared_user','2026-12-22T00:00:00Z','first_login')`,
	} {
		exec(statement)
	}
	for _, id := range []string{"split_first", "original_first", "unanswered"} {
		exec(`INSERT INTO job_questions VALUES('project',?,'job','worker','agent','shared_user','Which?','','[]','','Paint','','open','',3,'2026-12-22T00:00:00Z','2026-12-22T01:00:00Z')`, id)
	}
	// Include a worker follow-up so only user replies can take a question.
	for _, answer := range []struct{ id, first, last string }{
		{"split_first", "split_login", "first_login"},
		{"original_first", "first_login", "split_login"},
	} {
		exec(`INSERT INTO job_question_replies(project_id,question_id,writer,user_id,worker_id,actor_id,body,message_id,created_at) VALUES('project',?,'user','shared_user','',?,'First','sent','2026-12-22T01:00:00Z')`, answer.id, answer.first)
		exec(`INSERT INTO job_question_replies(project_id,question_id,writer,user_id,worker_id,actor_id,body,message_id,created_at) VALUES('project',?,'worker','','worker','agent','Follow-up','sent','2026-12-22T02:00:00Z')`, answer.id)
		exec(`INSERT INTO job_question_replies(project_id,question_id,writer,user_id,worker_id,actor_id,body,message_id,created_at) VALUES('project',?,'user','shared_user','',?,'Last','sent','2026-12-22T03:00:00Z')`, answer.id, answer.last)
	}
	for _, statement := range PeopleStep {
		exec(statement)
	}
	var original, split string
	if err := conn.QueryRowContext(ctx, `SELECT (SELECT user_id FROM user_logins WHERE principal_id='first_login'),(SELECT user_id FROM user_logins WHERE principal_id='split_login')`).Scan(&original, &split); err != nil {
		t.Fatal(err)
	}
	if original != "shared_user" || split == original || split == "" {
		t.Fatalf("login identities not split: first %q, second %q", original, split)
	}
	for _, want := range []struct{ id, first, last string }{
		{"split_first", split, original},
		{"original_first", original, split},
	} {
		var owner, first, last string
		if err := conn.QueryRowContext(ctx, `SELECT taken_by,
		 (SELECT user_id FROM job_question_replies r WHERE r.project_id=q.project_id AND r.question_id=q.id AND r.writer='user' ORDER BY sequence LIMIT 1),
		 (SELECT user_id FROM job_question_replies r WHERE r.project_id=q.project_id AND r.question_id=q.id AND r.writer='user' ORDER BY sequence DESC LIMIT 1)
		 FROM job_questions q WHERE q.project_id='project' AND q.id=?`, want.id).Scan(&owner, &first, &last); err != nil {
			t.Fatal(err)
		}
		if owner != want.first || first != want.first || last != want.last {
			t.Errorf("%s: owner=%q first=%q last=%q; want owner and first=%q last=%q", want.id, owner, first, last, want.first, want.last)
		}
	}
	var owner sql.NullString
	if err := conn.QueryRowContext(ctx, `SELECT taken_by FROM job_questions WHERE project_id='project' AND id='unanswered'`).Scan(&owner); err != nil || owner.Valid {
		t.Fatalf("unanswered question had owner: %+v, %v", owner, err)
	}
}
