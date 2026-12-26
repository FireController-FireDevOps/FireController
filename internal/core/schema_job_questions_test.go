package core

import (
	"database/sql"
	"fmt"
	"strings"
	"testing"
	"time"
)

func newPeopleStepFixture(t *testing.T) (*sql.Conn, func(string, ...any)) {
	t.Helper()
	ctx := t.Context()
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	conn, err := db.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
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
	return conn, exec
}

// Jobs v22 stored one person per project, so two logins could write replies as
// the same user. The v23 migration splits those logins while preserving both
// replies and assigning the question to its first actual answerer.
func TestPeopleStepKeepsFirstAnswererAfterSplittingLogins(t *testing.T) {
	ctx := t.Context()
	conn, exec := newPeopleStepFixture(t)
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

// Each base must take the first unoccupied suffixes in original row order,
// including when truncation merges different original names into one base.
func TestPeopleStepNamesWithManyDuplicateGroups(t *testing.T) {
	ctx := t.Context()
	conn, exec := newPeopleStepFixture(t)
	type rename struct{ id, old, want string }
	longBase := strings.Repeat("x", 18)
	longA := longBase + strings.Repeat("a", 55)
	longB := longBase + strings.Repeat("b", 55)
	names := []rename{
		{"alpha_first", "Alpha", "Alpha"},
		{"alpha_second", "ALPHA", "ALPHA 3"},
		{"alpha_third", "alpha", "alpha 5"},
		{"alpha_two", "alpha 2", "alpha 2"},
		{"alpha_four", "Alpha 4", "Alpha 4"},
		{"reserved_first", "Everyone", "Everyone 3"},
		{"reserved_second", "everyone", "everyone 5"},
		{"reserved_two", "EVERYONE 2", "EVERYONE 2"},
		{"reserved_four", "Everyone 4", "Everyone 4"},
		{"long_a_first", longA, longA},
		{"long_b_first", longB, longB},
		{"long_b_second", longB, longBase + " 3"},
		{"long_a_second", longA, longBase + " 4"},
		{"long_two", longBase + " 2", longBase + " 2"},
	}
	// A realistic worst case for the old cross product: each pair needs
	// only one free suffix, but the old step ranked every global candidate.
	for i := range 1000 {
		base := fmt.Sprintf("Pair-%04d", i)
		second := base + " 2"
		if i%10 == 0 {
			names = append(names, rename{base + "_occupied", second, second})
			second = base + " 3"
		}
		names = append(names, rename{base + "_first", base, base}, rename{base + "_second", base, second})
	}
	for _, name := range names {
		exec(`INSERT INTO users VALUES(?,?,'2026-12-22T00:00:00Z','first_login')`, name.id, name.old)
	}
	start := time.Now()
	for _, statement := range PeopleStep {
		exec(statement)
	}
	t.Logf("PeopleStep with %d seeded names completed in %s", len(names), time.Since(start))
	for _, name := range names {
		var got string
		if err := conn.QueryRowContext(ctx, `SELECT name FROM users WHERE id=?`, name.id).Scan(&got); err != nil || got != name.want {
			t.Fatalf("%s: got %q, want %q (%v)", name.id, got, name.want, err)
		}
	}
	var count, distinct int
	if err := conn.QueryRowContext(ctx, `SELECT count(*),count(DISTINCT lower(name)) FROM users`).Scan(&count, &distinct); err != nil || count != distinct || count != len(names)+2 {
		t.Fatalf("name collision or loss: rows=%d unique=%d err=%v", count, distinct, err)
	}
}
