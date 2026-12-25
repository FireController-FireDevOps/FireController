package instancehealth_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/instancehealth"
)

func TestDueBranchNoticesIsolateIssueFailure(t *testing.T) {
	for _, phase := range []string{"opening", "reminder"} {
		t.Run(phase, func(t *testing.T) {
			f := setup(t)
			exec := func(query string, args ...any) {
				t.Helper()
				if _, err := f.store.DB().ExecContext(t.Context(), query, args...); err != nil {
					t.Fatal(err)
				}
			}
			for _, project := range []string{f.home, f.other} {
				exec(`INSERT INTO project_watched_branches VALUES(?, '["develop"]',1,'test','2026-01-01T00:00:00Z')`, project)
			}
			blocked := &branchFixture{head: strings.Repeat("a", 40), red: true, name: "blocked-build"}
			healthy := &branchFixture{head: strings.Repeat("b", 40), red: true, name: "healthy-build"}
			now := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
			monitor := instancehealth.New(f.store, instancehealth.Config{
				Now: func() time.Time { return now },
				BranchCI: func(_ context.Context, project string) instancehealth.BranchCIReader {
					if project == f.home {
						return blocked
					}
					return healthy
				},
			})
			// Observe both issues before enabling delivery, so each phase can
			// refuse the first actual issue in the scheduled queue's ID order.
			if err := monitor.Check(t.Context()); err != nil {
				t.Fatal(err)
			}
			var detail string
			if err := f.store.DB().QueryRowContext(t.Context(), `SELECT detail FROM instance_health_issues WHERE kind='branch_ci_failed' ORDER BY id LIMIT 1`).Scan(&detail); err != nil {
				t.Fatal(err)
			}
			blockedName, healthyName := "blocked-build", "healthy-build"
			if strings.Contains(detail, healthyName) {
				blockedName, healthyName = healthyName, blockedName
			} else if !strings.Contains(detail, blockedName) {
				t.Fatalf("first issue did not match either fixture: %s", detail)
			}
			if w := f.do(http.MethodPut, "/api/v1/projects/"+f.home+"/health/settings", f.admin, "", map[string]any{
				"operations_home_project_id": f.home, "operators": []string{f.operator, f.observer},
			}); w.Code != http.StatusOK {
				t.Fatal(w.Code, w.Body.String())
			}
			lead := "issue opened"
			if phase == "reminder" {
				if err := monitor.Check(t.Context()); err != nil {
					t.Fatal(err)
				}
				now = now.Add(25 * time.Hour)
				lead = "reminder 1 of 3"
			}
			// The scheduled roster is ordered by worker ID. Refuse the exact
			// second recipient only after the first recipient's message is staged.
			first, last := min(f.operator, f.observer), max(f.operator, f.observer)
			exec(fmt.Sprintf(`CREATE TRIGGER refuse_due_branch_notice BEFORE INSERT ON inbox_messages
 WHEN NEW.recipient_worker_id='%s' AND NEW.body LIKE '%%%s%%'
 AND EXISTS (SELECT 1 FROM inbox_messages AS first_message
  WHERE first_message.project_id=NEW.project_id AND first_message.recipient_worker_id='%s'
   AND first_message.body=NEW.body)
 BEGIN SELECT RAISE(ABORT, 'test scheduled notice unavailable'); END`, last, blockedName, first))
			assert := func(build string, want int) {
				t.Helper()
				for _, recipient := range []string{f.operator, f.observer} {
					var got int
					err := f.store.DB().QueryRowContext(t.Context(), `SELECT count(*) FROM inbox_messages WHERE project_id=? AND recipient_worker_id=? AND body LIKE ?`,
						f.home, recipient, "FireController health "+lead+"%"+build+"%").Scan(&got)
					if err != nil || got != want {
						t.Fatalf("%s by recipient: count=%d want=%d err=%v", build, got, want, err)
					}
				}
				var notified string
				var reminders int
				err := f.store.DB().QueryRowContext(t.Context(), `SELECT notified_at,reminders FROM instance_health_issues WHERE kind='branch_ci_failed' AND detail LIKE ?`,
					"%"+build+"%").Scan(&notified, &reminders)
				if err != nil || phase == "opening" && ((notified != "") != (want == 1) || reminders != 0) ||
					phase == "reminder" && (notified == "" || reminders != want) {
					t.Fatalf("%s: notified=%q reminders=%d want deliveries=%d err=%v", build, notified, reminders, want, err)
				}
			}
			if err := monitor.Check(t.Context()); !errors.Is(err, instancehealth.ErrScheduledInbox) {
				t.Fatalf("expected scheduled Inbox error, got %v", err)
			}
			assert(blockedName, 0)
			assert(healthyName, 1)
			if err := monitor.Check(t.Context()); !errors.Is(err, instancehealth.ErrScheduledInbox) {
				t.Fatalf("expected failed issue to remain due, got %v", err)
			}
			assert(blockedName, 0)
			assert(healthyName, 1)
			exec(`DROP TRIGGER refuse_due_branch_notice`)
			if err := monitor.Check(t.Context()); err != nil {
				t.Fatal(err)
			}
			assert(blockedName, 1)
			assert(healthyName, 1)
			if err := monitor.Check(t.Context()); err != nil {
				t.Fatal(err)
			}
			assert(blockedName, 1)
			assert(healthyName, 1)
		})
	}
}
