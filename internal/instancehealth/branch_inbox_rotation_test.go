package instancehealth_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/instancehealth"
)

func TestBranchInboxRotatesPastFullFailingPage(t *testing.T) {
	t.Run("all refused", func(t *testing.T) { assertBranchInboxRotates(t, false) })
	t.Run("deliverable sibling after refusal", func(t *testing.T) { assertBranchInboxRotates(t, true) })
}

func assertBranchInboxRotates(t *testing.T, samePageSibling bool) {
	t.Helper()
	f := setup(t)
	if w := f.do(http.MethodPut, "/api/v1/projects/"+f.home+"/health/settings", f.admin, "", map[string]any{"operations_home_project_id": f.home, "operators": []string{f.operator}}); w.Code != http.StatusOK {
		t.Fatal(w.Code, w.Body.String())
	}
	now := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	at := now.Format(time.RFC3339)
	exec := func(query string, args ...any) {
		t.Helper()
		if _, err := f.store.DB().ExecContext(t.Context(), query, args...); err != nil {
			t.Fatal(err)
		}
	}
	for group := range 6 {
		project := fmt.Sprintf("project-%d", group)
		exec("INSERT INTO projects VALUES(?,?,?,?)", project, project, 90000+group, "owner/"+project)
		var branches []string
		for n := group * 10; n < min(51, (group+1)*10); n++ {
			branch := fmt.Sprintf("branch-%03d", n)
			branches = append(branches, branch)
			detail := fmt.Sprintf("fixture-refuse-%03d", n)
			switch {
			case n == 50:
				detail = "fixture-tail"
			case n == 1 && samePageSibling:
				detail = "fixture-same-page-sibling"
			}
			exec(`INSERT INTO instance_health_issues(id,kind,subject,severity,state,first_seen_at,last_seen_at,occurrences,detail,resolved_at,resolution_note,notified_at,reminders,last_reminder_at,last_push_at,clear_pushed_at) VALUES(?,'branch_ci_failed',?,'warning','open',?,?,1,?,'','','',0,'','','')`, fmt.Sprintf("issue-%03d", n), project+" "+branch, at, at, detail)
		}
		names, err := json.Marshal(branches)
		if err != nil {
			t.Fatal(err)
		}
		exec("INSERT INTO project_watched_branches VALUES(?,?,1,'synthetic',?)", project, string(names), at)
	}
	exec(`CREATE TRIGGER refuse_first_notice_page BEFORE INSERT ON inbox_messages WHEN NEW.body LIKE '%fixture-refuse%' BEGIN SELECT RAISE(ABORT,'fixture refusal'); END`)
	sampledTick := false
	pollTime := now.Add(time.Minute)
	noticeTime := now.Add(2 * time.Minute)
	pollStarted := false
	monitor := instancehealth.New(f.store, instancehealth.Config{Now: func() time.Time {
		if !sampledTick {
			sampledTick = true
			return now
		}
		if !pollStarted {
			return pollTime
		}
		return noticeTime
	}, BranchCI: func(context.Context, string) instancehealth.BranchCIReader {
		pollStarted = true
		return nil
	}})
	assertNotice := func(marker string, want int) {
		t.Helper()
		var got int
		err := f.store.DB().QueryRowContext(t.Context(), "SELECT count(*) FROM inbox_messages WHERE body LIKE ?", "%"+marker+"%").Scan(&got)
		if err != nil || got != want {
			t.Fatalf("%s=%d want=%d err=%v", marker, got, want, err)
		}
	}
	if err := monitor.Check(t.Context()); !errors.Is(err, instancehealth.ErrScheduledInbox) {
		t.Fatalf("first pass: %v", err)
	}
	assertNotice("fixture-tail", 0)
	if samePageSibling {
		assertNotice("fixture-same-page-sibling", 1)
		var marker string
		if err := f.store.DB().QueryRowContext(t.Context(), "SELECT notified_at FROM instance_health_issues WHERE id='issue-001'").Scan(&marker); err != nil {
			t.Fatal(err)
		}
		delivered, err := time.Parse(time.RFC3339Nano, marker)
		if err != nil || !delivered.Equal(noticeTime) {
			t.Fatalf("branch marker %q used tick start, want %s: %v", marker, noticeTime, err)
		}
	}
	if err := monitor.Check(t.Context()); err != nil {
		t.Fatalf("second pass: %v", err)
	}
	assertNotice("fixture-tail", 1)
	if err := monitor.Check(t.Context()); !errors.Is(err, instancehealth.ErrScheduledInbox) {
		t.Fatalf("wrapped pass: %v", err)
	}
	assertNotice("fixture-tail", 1)
	exec("DROP TRIGGER refuse_first_notice_page")
	for range 4 {
		if err := monitor.Check(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	for n := range 50 {
		if n != 1 || !samePageSibling {
			assertNotice(fmt.Sprintf("fixture-refuse-%03d", n), 1)
		}
	}
	assertNotice("fixture-tail", 1)
	if samePageSibling {
		assertNotice("fixture-same-page-sibling", 1)
	}

}
