package instancehealth_test

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/inbox"
	"github.com/FireController-FireDevOps/FireController/internal/instancehealth"
)

func TestChangedBranchFailureAfterManualCloseHasSingleContactOpening(t *testing.T) {
	f := setup(t)
	base := "/api/v1/projects/" + f.home + "/health"
	if w := f.do(http.MethodPut, base+"/settings", f.admin, "", map[string]any{
		"operations_home_project_id": f.home, "operators": []string{f.operator},
	}); w.Code != http.StatusOK {
		t.Fatal(w.Code, w.Body.String())
	}
	if err := inbox.EnsureRolesSchema(t.Context(), f.store); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.DB().Exec(`INSERT INTO project_watched_branches VALUES(?, '["develop"]',1,'test','2026-01-01T00:00:00Z')`, f.home); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.DB().Exec(`INSERT INTO project_roles VALUES(?,'contact',?,1,'test','2026-01-01T00:00:00Z')`, f.home, f.operator); err != nil {
		t.Fatal(err)
	}

	p := &branchFixture{head: strings.Repeat("a", 40), red: true, name: "first-build"}
	now := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	m := instancehealth.New(f.store, instancehealth.Config{Now: func() time.Time { return now }, BranchCI: func(context.Context, string) instancehealth.BranchCIReader { return p }})
	if err := m.Check(t.Context()); err != nil {
		t.Fatal(err)
	}
	var prior string
	if err := f.store.DB().QueryRow(`SELECT id FROM instance_health_issues WHERE kind='branch_ci_failed' AND state='open'`).Scan(&prior); err != nil {
		t.Fatal(err)
	}
	if w := f.doKey(http.MethodPost, base+"/issues/"+prior+"/resolve", f.admin, f.operator, "close-first-branch-issue",
		map[string]string{"note": "checked first build"}); w.Code != http.StatusOK {
		t.Fatal(w.Code, w.Body.String())
	}
	p.name = "second-build"
	now = now.Add(time.Minute)
	if err := m.Check(t.Context()); err != nil {
		t.Fatal(err)
	}
	var count, contacts int
	if err := f.store.DB().QueryRow(`SELECT count(*), count(CASE WHEN origin_kind='controller' AND body LIKE 'Branch develop is red%' THEN 1 END)
 FROM inbox_messages WHERE project_id=? AND recipient_worker_id=? AND body LIKE '%second-build%'`, f.home, f.operator).Scan(&count, &contacts); err != nil || count != 1 || contacts != 1 {
		t.Fatalf("changed failure messages=%d contact openings=%d want 1 each: %v", count, contacts, err)
	}
}

func TestBranchContactRetryDoesNotRepeatCommittedOperatorOpening(t *testing.T) {
	f := setup(t)
	base := "/api/v1/projects/" + f.home + "/health"
	if w := f.do(http.MethodPut, base+"/settings", f.admin, "", map[string]any{
		"operations_home_project_id": f.home, "operators": []string{f.operator},
	}); w.Code != http.StatusOK {
		t.Fatal(w.Code, w.Body.String())
	}
	if err := inbox.EnsureRolesSchema(t.Context(), f.store); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.DB().Exec(`INSERT INTO project_watched_branches VALUES(?, '["develop"]',1,'test','2026-01-01T00:00:00Z')`, f.home); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.DB().Exec(`INSERT INTO project_roles VALUES(?,'contact',?,1,'test','2026-01-01T00:00:00Z')`, f.home, f.operator); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.DB().Exec(`CREATE TRIGGER refuse_contact_opening BEFORE INSERT ON inbox_messages
 WHEN NEW.body LIKE 'Branch develop is red%' BEGIN SELECT RAISE(ABORT, 'test contact unavailable'); END`); err != nil {
		t.Fatal(err)
	}
	p := &branchFixture{head: strings.Repeat("a", 40), red: true, name: "first-build"}
	now := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	m := instancehealth.New(f.store, instancehealth.Config{Now: func() time.Time { return now }, BranchCI: func(context.Context, string) instancehealth.BranchCIReader { return p }})
	if err := m.Check(t.Context()); err == nil {
		t.Fatal("expected contact failure, not operator failure")
	}
	count := func(name string, want int) {
		t.Helper()
		var got int
		if err := f.store.DB().QueryRow(`SELECT count(*) FROM inbox_messages WHERE project_id=? AND recipient_worker_id=?
 AND body LIKE ?`, f.home, f.operator, "%"+name+"%").Scan(&got); err != nil || got != want {
			t.Fatalf("%s messages=%d want %d: %v", name, got, want, err)
		}
	}
	inboxCount := func() int {
		t.Helper()
		var n int
		if err := f.store.DB().QueryRow(`SELECT count(*) FROM inbox_messages WHERE project_id=?`, f.home).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	count("first-build", 1)
	beforeRetry := inboxCount()
	if _, err := f.store.DB().Exec(`DROP TRIGGER refuse_contact_opening`); err != nil {
		t.Fatal(err)
	}
	p.head = strings.Repeat("b", 40) // Same failure occurrence on a later head.
	now = now.Add(time.Minute)
	if err := m.Check(t.Context()); err != nil {
		t.Fatal(err)
	}
	count("first-build", 1)
	if afterRetry := inboxCount(); afterRetry != beforeRetry {
		t.Fatalf("retry added an inbox message: before=%d after=%d", beforeRetry, afterRetry)
	}
	var raw string
	var committed struct {
		Failed []string `json:"failed"`
	}
	if err := f.store.DB().QueryRow(`SELECT value FROM metadata WHERE key=?`, "instance_health:branch_ci:"+f.home+" develop").Scan(&raw); err != nil {
		t.Fatalf("retry did not persist the first failure transition: %v", err)
	}
	if err := json.Unmarshal([]byte(raw), &committed); err != nil || !slices.Equal(committed.Failed, []string{"first-build"}) {
		t.Fatalf("retry persisted the wrong branch failure: %q, %v", raw, err)
	}
	p.name = "second-build"
	now = now.Add(time.Minute)
	if err := m.Check(t.Context()); err != nil {
		t.Fatal(err)
	}
	count("first-build", 1)
	count("second-build", 1)
	p.name = "first-build"
	now = now.Add(time.Minute)
	if err := m.Check(t.Context()); err != nil {
		t.Fatal(err)
	}
	count("first-build", 2)
}

func TestBranchDueOpeningWaitsForDetectorCommitOrDeduplicatesContactRetry(t *testing.T) {
	for _, scenario := range []string{"contact retry", "green rollback", "snapshot failure", "changed failure after contact opening"} {
		t.Run(scenario, func(t *testing.T) {
			f := setup(t)
			operators := []string{f.operator}
			if scenario == "changed failure after contact opening" {
				operators = append(operators, f.observer)
			}
			if w := f.do(http.MethodPut, "/api/v1/projects/"+f.home+"/health/settings", f.admin, "", map[string]any{
				"operations_home_project_id": f.home, "operators": operators,
			}); w.Code != http.StatusOK {
				t.Fatal(w.Code, w.Body.String())
			}
			if err := inbox.EnsureRolesSchema(t.Context(), f.store); err != nil {
				t.Fatal(err)
			}
			exec := func(query string, args ...any) {
				t.Helper()
				if _, err := f.store.DB().Exec(query, args...); err != nil {
					t.Fatal(err)
				}
			}
			exec(`INSERT INTO project_watched_branches VALUES(?, '["develop"]',1,'test','2026-01-01T00:00:00Z')`, f.home)
			exec(`INSERT INTO project_roles VALUES(?,'contact',?,1,'test','2026-01-01T00:00:00Z')`, f.home, f.operator)
			match := "NEW.body LIKE '%first-build%'"
			if scenario == "changed failure after contact opening" {
				match += " AND NEW.body LIKE 'FireController health %'"
			}
			exec(`CREATE TRIGGER refuse_branch_openings BEFORE INSERT ON inbox_messages
 WHEN ` + match + ` BEGIN SELECT RAISE(ABORT, 'test opening unavailable'); END`)
			p := &branchFixture{head: strings.Repeat("a", 40), red: true, name: "first-build"}
			m := instancehealth.New(f.store, instancehealth.Config{BranchCI: func(context.Context, string) instancehealth.BranchCIReader { return p }})
			if err := m.Check(t.Context()); err == nil {
				t.Fatal("expected initial failed branch deliveries")
			}
			assertNotices := func(want int) {
				t.Helper()
				var count int
				if err := f.store.DB().QueryRow(`SELECT count(*) FROM inbox_messages WHERE project_id=? AND recipient_worker_id=? AND body LIKE '%first-build%'`,
					f.home, f.operator).Scan(&count); err != nil || count != want {
					t.Fatalf("opening messages=%d want=%d err=%v", count, want, err)
				}
			}
			exec(`DROP TRIGGER refuse_branch_openings`)
			if scenario == "changed failure after contact opening" {
				assertNotices(1)
				p.name = "second-build"
				exec(`CREATE TRIGGER refuse_changed_contact BEFORE INSERT ON inbox_messages
 WHEN NEW.body LIKE 'Branch develop is red%' BEGIN SELECT RAISE(ABORT, 'test contact unavailable'); END`)
				if err := m.Check(t.Context()); err == nil {
					t.Fatal("expected isolated contact failure")
				}
				var count int
				if err := f.store.DB().QueryRow(`SELECT count(*) FROM inbox_messages WHERE project_id=? AND recipient_worker_id=?
AND body LIKE 'FireController health %second-build%'`, f.home, f.operator).Scan(&count); err != nil || count != 1 {
					t.Fatalf("operator did not receive the pending new occurrence: %d, %v", count, err)
				}
				exec(`DROP TRIGGER refuse_changed_contact`)
				if err := m.Check(t.Context()); err != nil {
					t.Fatal(err)
				}
				if err := f.store.DB().QueryRow(`SELECT count(*) FROM inbox_messages WHERE project_id=? AND recipient_worker_id=?
AND body LIKE '%second-build%'`, f.home, f.operator).Scan(&count); err != nil || count != 1 {
					t.Fatalf("retry duplicated the committed operator occurrence: %d, %v", count, err)
				}
				assertNotices(1)
				p.name = "first-build"
				if err := m.Check(t.Context()); err != nil {
					t.Fatal(err)
				}
				assertNotices(2)
				return
			}
			assertNotices(0)
			var originalID string
			if scenario == "snapshot failure" || scenario == "green rollback" {
				if err := f.store.DB().QueryRowContext(t.Context(), `SELECT id FROM instance_health_issues WHERE kind='branch_ci_failed' AND subject=? AND state='open'`, f.home+" develop").Scan(&originalID); err != nil || originalID == "" {
					t.Fatalf("initial branch issue not retained: id=%q err=%v", originalID, err)
				}
			}
			assertIssueState := func(want string) {
				t.Helper()
				var state string
				if err := f.store.DB().QueryRowContext(t.Context(), `SELECT state FROM instance_health_issues WHERE id=?`, originalID).Scan(&state); err != nil || state != want {
					t.Fatalf("original branch issue %q state=%q want=%q err=%v", originalID, state, want, err)
				}
			}
			if scenario == "snapshot failure" {
				p.red = false
				p.workflowConclusion = "success"
				exec(`UPDATE project_watched_branches SET branches_json='["develop",""]' WHERE project_id=?`, f.home)
				if err := m.Check(t.Context()); err == nil {
					t.Fatal("expected local branch snapshot failure")
				}
				assertNotices(0)
				assertIssueState("open")
				exec(`UPDATE project_watched_branches SET branches_json='["develop"]' WHERE project_id=?`, f.home)
				if err := m.Check(t.Context()); err != nil {
					t.Fatal(err)
				}
				assertNotices(0)
				assertIssueState("resolved")
				return
			}
			if scenario == "green rollback" {
				p.red = false
				p.workflowConclusion = "success"
				exec(`CREATE TRIGGER refuse_branch_resolution BEFORE UPDATE OF state ON instance_health_issues
 WHEN OLD.kind='branch_ci_failed' AND NEW.state='resolved' BEGIN SELECT RAISE(ABORT, 'test detector write unavailable'); END`)
				if err := m.Check(t.Context()); err == nil {
					t.Fatal("expected branch detector transaction rollback")
				}
				assertNotices(0)
				assertIssueState("open")
				exec(`DROP TRIGGER refuse_branch_resolution`)
				if err := m.Check(t.Context()); err != nil {
					t.Fatal(err)
				}
				assertNotices(0)
				assertIssueState("resolved")
				return
			}
			if err := m.Check(t.Context()); err != nil {
				t.Fatal(err)
			}
			assertNotices(1)
		})
	}
}

type branchReaderOnHead struct {
	*branchFixture
	onHead func()
}

func (r branchReaderOnHead) BranchHead(ctx context.Context, repository, branch string) (string, error) {
	r.onHead()
	return r.branchFixture.BranchHead(ctx, repository, branch)
}

func TestUnwatchDuringCollectionClosesUnpersistedBranchOpening(t *testing.T) {
	f := setup(t)
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := f.store.DB().ExecContext(t.Context(), query, args...); err != nil {
			t.Fatal(err)
		}
	}
	if err := inbox.EnsureRolesSchema(t.Context(), f.store); err != nil {
		t.Fatal(err)
	}
	exec(`INSERT INTO project_watched_branches VALUES(?, '["develop"]',1,'test','2026-01-01T00:00:00Z')`, f.home)
	exec(`INSERT INTO project_roles VALUES(?,'contact',?,1,'test','2026-01-01T00:00:00Z')`, f.home, f.operator)
	exec(`CREATE TRIGGER refuse_contact_before_unwatch BEFORE INSERT ON inbox_messages
 WHEN NEW.body LIKE 'Branch develop is red%' BEGIN SELECT RAISE(ABORT, 'test unavailable'); END`)
	now := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	p := &branchFixture{head: strings.Repeat("a", 40), red: true, name: "removed-build"}
	remove := false
	reader := branchReaderOnHead{p, func() {
		if remove {
			exec(`DELETE FROM project_watched_branches WHERE project_id=?`, f.home)
		}
	}}
	m := instancehealth.New(f.store, instancehealth.Config{Now: func() time.Time { return now },
		BranchCI: func(context.Context, string) instancehealth.BranchCIReader { return reader }})
	if err := m.Check(t.Context()); err == nil {
		t.Fatal("expected the contact opening to fail")
	}
	var stateCount int
	if err := f.store.DB().QueryRowContext(t.Context(), `SELECT count(*) FROM metadata WHERE key=?`,
		"instance_health:branch_ci:"+f.home+" develop").Scan(&stateCount); err != nil || stateCount != 0 {
		t.Fatalf("expected no retained branch state: count=%d err=%v", stateCount, err)
	}
	getIssue := func(want string) {
		t.Helper()
		var state, notified string
		err := f.store.DB().QueryRowContext(t.Context(), `SELECT state,notified_at FROM instance_health_issues WHERE subject=? AND kind='branch_ci_failed'`,
			f.home+" develop").Scan(&state, &notified)
		if err != nil || state != want || notified != "" {
			t.Fatalf("unwatch issue state=%q notified=%q expected %q and no opening, err=%v", state, notified, want, err)
		}
	}
	getIssue("open")
	if w := f.do(http.MethodPut, "/api/v1/projects/"+f.home+"/health/settings", f.admin, "", map[string]any{
		"operations_home_project_id": f.home, "operators": []string{f.operator},
	}); w.Code != http.StatusOK {
		t.Fatal(w.Code, w.Body.String())
	}
	now = now.Add(time.Minute)
	remove = true
	if err := m.Check(t.Context()); err != nil {
		t.Fatal(err)
	}
	getIssue("resolved")
	var count int
	if err := f.store.DB().QueryRowContext(t.Context(), `SELECT count(*) FROM inbox_messages WHERE body LIKE '%removed-build%'`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("removed watch sent opening: count=%d err=%v", count, err)
	}
}

func TestCommittedRedChangeWithoutContactReleasesPriorOccurrence(t *testing.T) {
	f := setup(t)
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := f.store.DB().ExecContext(t.Context(), query, args...); err != nil {
			t.Fatal(err)
		}
	}
	if w := f.do(http.MethodPut, "/api/v1/projects/"+f.home+"/health/settings", f.admin, "", map[string]any{
		"operations_home_project_id": f.home, "operators": []string{f.operator},
	}); w.Code != http.StatusOK {
		t.Fatal(w.Code, w.Body.String())
	}
	if err := inbox.EnsureRolesSchema(t.Context(), f.store); err != nil {
		t.Fatal(err)
	}
	exec(`INSERT INTO project_watched_branches VALUES(?, '["develop"]',1,'test','2026-01-01T00:00:00Z')`, f.home)
	addContact := func() {
		exec(`INSERT INTO project_roles VALUES(?,'contact',?,1,'test','2026-01-01T00:00:00Z')`, f.home, f.operator)
	}
	addContact()
	exec(`CREATE TRIGGER refuse_first_contact BEFORE INSERT ON inbox_messages
 WHEN NEW.body LIKE 'Branch develop is red%' BEGIN SELECT RAISE(ABORT, 'test unavailable'); END`)
	now := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	p := &branchFixture{head: strings.Repeat("a", 40), red: true, name: "original-build"}
	m := instancehealth.New(f.store, instancehealth.Config{Now: func() time.Time { return now },
		BranchCI: func(context.Context, string) instancehealth.BranchCIReader { return p }})
	check := func(wantErr bool) {
		t.Helper()
		now = now.Add(time.Minute)
		if err := m.Check(t.Context()); (err != nil) != wantErr {
			t.Fatalf("monitor check err=%v expected failure=%t", err, wantErr)
		}
	}
	countContact := func(want int) {
		t.Helper()
		var count int
		if err := f.store.DB().QueryRowContext(t.Context(), `SELECT count(*) FROM inbox_messages WHERE body LIKE 'Branch develop is red%original-build%' AND project_id=? AND recipient_worker_id=?`,
			f.home, f.operator).Scan(&count); err != nil || count != want {
			t.Fatalf("original-build contact notices=%d want=%d err=%v", count, want, err)
		}
	}
	check(true) // Failing contact; same worker's operator opening commits A.
	exec(`DROP TRIGGER refuse_first_contact`)
	check(false) // Retry of the same A is suppressed, not a new occurrence.
	countContact(0)
	exec(`DELETE FROM project_roles WHERE project_id=? AND role='contact'`, f.home)
	p.name = "intervening-build"
	check(false) // A committed B without a recipient still advances occurrence.
	getCursor := func() string {
		t.Helper()
		var cursor string
		err := f.store.DB().QueryRowContext(t.Context(), `SELECT value FROM metadata WHERE key=?`,
			"instance_health:branch_contact_notice:"+f.home+" develop").Scan(&cursor)
		if err != nil {
			t.Fatalf("committed transition without recipient has no cursor: %v", err)
		}
		return cursor
	}
	cursor := getCursor()
	check(false) // Steady B without a contact is not a new occurrence.
	if got := getCursor(); got != cursor {
		t.Fatalf("steady red advanced the cursor: %q -> %q", cursor, got)
	}
	addContact()
	check(false) // Re-eligibility alone does not replay B.
	if got := getCursor(); got != cursor {
		t.Fatalf("contact eligibility advanced the cursor: %q -> %q", cursor, got)
	}
	countContact(0)
	p.name = "original-build"
	check(false)
	countContact(1)
	check(false)
	for pattern, want := range map[string]int{
		"FireController health %original-build%": 1,
		"Branch develop is red%original-build%":  1,
		"%intervening-build%":                    0,
	} {
		var count int
		err := f.store.DB().QueryRowContext(t.Context(), `SELECT count(*) FROM inbox_messages WHERE body LIKE ? AND project_id=? AND recipient_worker_id=?`,
			pattern, f.home, f.operator).Scan(&count)
		if err != nil || count != want {
			t.Fatalf("%s: count=%d want=%d err=%v", pattern, count, want, err)
		}
	}
}
