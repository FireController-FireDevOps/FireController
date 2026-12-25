package instancehealth_test

import (
	"context"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/instancehealth"
	"github.com/FireController-FireDevOps/FireController/internal/reviewexec"
)

// A record nobody can read asks the coordinator of the PR's own project once,
// tells the PR's review owner once that it did, and both go away with it.
func TestUnreadableRecordAsksTheProjectsCoordinator(t *testing.T) {
	f := setup(t)
	f.route()
	project := "/api/v1/projects/" + f.other
	coordinator := f.create(project+"/workers", map[string]any{"name": "Coordinator"})
	builder := f.create(project+"/workers", map[string]any{"name": "Builder"})
	now := time.Now().UTC()
	if _, err := f.store.DB().Exec(`INSERT INTO review_pr_followers(project_id,pull_number,worker_id,mode,revision,updated_at) VALUES(?,7,?,'follow',1,?)`, f.other, builder, now.Format(time.RFC3339Nano)); err != nil {
		t.Fatal(err)
	}
	review := reviewexec.UnreadableReview{ProjectID: f.other, PullNumber: 7}
	held := []reviewexec.RecordHold{{ProjectID: f.other, PullNumber: 7, Record: "reviews_left", Channel: "cli", Problem: "Can't tell how many reviews are left.",
		Actions: []reviewexec.RecordFixOption{{Action: "set_reviews_left", Label: "Set reviews left", Effect: "Saves the number you give."}}}}
	m := instancehealth.New(f.store, instancehealth.Config{DataDir: f.dir, Now: func() time.Time { return now },
		UnreadableRecords: func(_ context.Context, open []string) (reviewexec.UnreadableReport, error) {
			report := reviewexec.UnreadableReport{Holds: held}
			if len(held) == 0 && slices.Contains(open, review.Subject()) {
				report.Clean = []reviewexec.UnreadableReview{review}
			}
			return report, nil
		}})
	check := func() {
		t.Helper()
		if err := m.Check(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	told := func(worker, text string, total, waiting int) {
		t.Helper()
		var gotTotal, gotWaiting int
		if err := f.store.DB().QueryRow(`SELECT count(*),coalesce(sum(a.inactive=0),0) FROM inbox_messages m JOIN inbox_attention a ON a.project_id=m.project_id AND a.message_id=m.id
 WHERE m.recipient_worker_id=? AND instr(m.body,?)>0`, worker, text).Scan(&gotTotal, &gotWaiting); err != nil || gotTotal != total || gotWaiting != waiting {
			t.Fatalf("%q: %d messages, %d waiting, want %d and %d (%v)", text, gotTotal, gotWaiting, total, waiting, err)
		}
	}
	const note = "The coordinator has been asked to fix this; you don't need to do anything."

	check() // Without a coordinator only the operators hear.
	told(coordinator, "review_record_fix", 0, 0)
	told(builder, note, 0, 0)
	if w := f.do(http.MethodPut, project+"/roles/coordinator", f.admin, "", map[string]any{"worker_id": coordinator, "expected_revision": 0}); w.Code != http.StatusOK {
		t.Fatal(w.Code, w.Body.String())
	}
	for range 2 {
		check()
		told(coordinator, "Can't tell how many reviews are left. ", 1, 1)
		told(coordinator, "review_record_holds (pull_number 7)", 1, 1)
		told(coordinator, "Set reviews left (set_reviews_left): Saves the number you give.", 1, 1)
		told(builder, note, 1, 1)
		told(builder, "review_record_fix", 0, 0)
	}
	// The record's own text can change while it waits. The first message stands.
	held = slices.Clone(held)
	held[0].Problem = "Can't tell how many reviews are left, after 3 already done."
	now = now.Add(2 * time.Hour)
	check()
	told(coordinator, "review_record_fix", 1, 1)
	told(builder, note, 1, 1)
	kept := held
	held = nil
	check()
	told(coordinator, "review_record_fix", 1, 0)
	told(builder, note, 1, 0)
	var state string
	if err := f.store.DB().QueryRow(`SELECT state FROM instance_health_issues WHERE subject=?`, review.Subject()).Scan(&state); err != nil || state != "resolved" {
		t.Fatal("the issue did not clear", state, err)
	}
	held = kept // A new stuck spell asks again.
	now = now.Add(time.Hour)
	check()
	told(coordinator, "review_record_fix", 2, 1)
	told(builder, note, 2, 1)
}
