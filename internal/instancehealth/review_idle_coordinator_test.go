package instancehealth_test

import (
	"context"
	"database/sql"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/backuphealth"
	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/instancehealth"
	"github.com/FireController-FireDevOps/FireController/internal/reviews"
)

// The coordinator hears about a stuck review once, with the owner's first
// reminder: never the opening notice, never a later reminder, nothing when
// the wait cleared first, and no copy when the owner is the coordinator.
func TestStuckReviewReminderCopiesCoordinatorOnce(t *testing.T) {
	for _, mode := range []string{"separate coordinator", "owner is coordinator", "cleared before reminder"} {
		t.Run(mode, func(t *testing.T) {
			f := setup(t)
			f.route()
			owner := f.create("/api/v1/projects/"+f.other+"/workers", map[string]any{"name": "Review owner"})
			coordinator := owner
			if mode != "owner is coordinator" {
				coordinator = f.create("/api/v1/projects/"+f.other+"/workers", map[string]any{"name": "Coordinator"})
			}
			if w := f.do(http.MethodPut, "/api/v1/projects/"+f.other+"/roles/coordinator", f.admin, "", map[string]any{"expected_revision": 0, "worker_id": coordinator}); w.Code != http.StatusOK {
				t.Fatal(w.Code, w.Body.String())
			}
			head, base := strings.Repeat("a", 40), strings.Repeat("b", 40)
			scope := core.Scope{ProjectID: f.other, PrincipalID: "service-lifecycle-sync"}
			publish := func(ci string, initialize bool) {
				t.Helper()
				if err := f.store.BackgroundWrite(t.Context(), func(ctx context.Context, tx *sql.Tx) error {
					var repo int64
					if err := tx.QueryRowContext(ctx, `SELECT github_repository_id FROM projects WHERE id=?`, f.other).Scan(&repo); err != nil {
						return err
					}
					if initialize {
						if err := seedExecutionConfig(ctx, tx, scope.ProjectID, 7); err != nil {
							return err
						}
						if _, err := reviews.PublishExecutionQueue(ctx, tx, scope, nil, []int64{7}, 0); err != nil {
							return err
						}
						if err := reviews.AutoFollow(ctx, tx, core.Scope{ProjectID: f.other, WorkerID: owner}, 7); err != nil {
							return err
						}
					}
					pins, err := reviews.PinSourceMetadata(ctx, tx, f.other, []int64{7})
					if err != nil {
						return err
					}
					draft := false
					_, err = reviews.PublishSourceStatus(ctx, tx, scope, repo, pins, []reviews.SourceStatus{
						{Pull: reviews.PullInput{Number: 7, Title: "Review due", State: "open", HeadSHA: head, BaseSHA: base, BaseRef: "main", IsDraft: &draft}, CIState: ci},
					})
					return err
				}); err != nil {
					t.Fatal(err)
				}
			}
			publish("failure", true)
			start := time.Now().UTC()
			now := start
			m := instancehealth.New(f.store, instancehealth.Config{
				DataDir: f.dir, Now: func() time.Time { return now }, Report: func(err error) { t.Errorf("monitor: %v", err) },
				LocalBackup: func(context.Context, *sql.Tx) (backuphealth.LocalRecord, error) {
					return backuphealth.LocalRecord{}, nil
				},
			})
			step := func(d time.Duration) {
				t.Helper()
				now = start.Add(d)
				if err := m.Check(t.Context()); err != nil {
					t.Fatal(err)
				}
			}
			count := func(worker, text string) int {
				t.Helper()
				var n int
				if err := f.store.DB().QueryRow(`SELECT count(*) FROM inbox_messages WHERE recipient_worker_id=? AND instr(body,?)>0`, worker, text).Scan(&n); err != nil {
					t.Fatal(err)
				}
				return n
			}
			const copyText = "You are this project's coordinator: you get this once"
			step(time.Hour + time.Minute)
			if count(owner, "PR #7 at aaaaaaaaaaaa still needs attention") != 1 || count(coordinator, copyText) != 0 {
				t.Fatal("the opening notice must reach only the owner")
			}
			if mode == "cleared before reminder" {
				publish("success", false)
				step(time.Hour + 30*time.Minute)
			}
			for _, h := range []int{2, 6, 10} {
				step(time.Duration(h)*time.Hour + 2*time.Minute)
			}
			reminders, copies := count(owner, "reminder: still blocked"), count(coordinator, copyText)
			switch mode {
			case "separate coordinator":
				if reminders != 3 || copies != 1 || len(pending(t, f.store, coordinator)) != 1 {
					t.Fatalf("owner reminders %d, coordinator copies %d", reminders, copies)
				}
				// The copy names the owner and clears with the condition.
				if count(coordinator, owner) != 1 {
					t.Fatal("the coordinator copy does not name the review owner")
				}
				publish("success", false)
				step(10*time.Hour + 3*time.Minute)
				if len(pending(t, f.store, coordinator)) != 0 {
					t.Fatal("a cleared wait left the coordinator copy pending")
				}
			case "owner is coordinator":
				if reminders != 3 || copies != 0 {
					t.Fatalf("owner reminders %d, duplicate copies %d", reminders, copies)
				}
			default:
				if reminders != 0 || copies != 0 {
					t.Fatalf("a cleared wait still sent: owner reminders %d, coordinator copies %d", reminders, copies)
				}
			}
		})
	}
}
