package reviewexec

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
)

type recordFaults map[string]string

func (f *turnFixture) recordFaults() recordFaults {
	faults := recordFaults{}
	WithRecordFaultReporter(func(_ context.Context, subject, detail string) error {
		faults[subject] = detail
		return nil
	})(f.e)
	return faults
}

func (r recordFaults) only(t *testing.T, e *Engine, pull string) {
	t.Helper()
	e.reportUnreadable(t.Context())
	detail := r["review_record_unreadable/"+attemptProject+"/"+pull]
	if len(r) != 1 || !strings.Contains(detail, "PR #"+pull+". Only that PR is held") || !strings.Contains(detail, "Project: ") {
		t.Fatal("the unreadable row was not reported for its PR alone", r)
	}
}

// The fault of 24 Dec 2026: one saved allowance answer, the newest on its
// login, stopped planning on every project and ended the program.
func TestUnreadableAllowanceHoldsOnlyItsOwnRequest(t *testing.T) {
	for name, damage := range map[string]string{
		"history": `UPDATE review_execution_transitions SET reason='unknown_reason' WHERE attempt_id=? AND state='held'`,
		"body":    `UPDATE review_cli_preflight SET body_json=json_set(body_json,'$.operation_id','other-operation') WHERE attempt_id=?`,
	} {
		t.Run(name, func(t *testing.T) {
			f := newTurnFixture(t, "cli", 2, 4)
			faults := f.recordFaults()
			damaged := f.ask(t, 2)
			a := f.claim(t, damaged)
			f.ask(t, 4)
			f.promote(t, 4)
			f.release(t, a, admitWithAllowance(t, f.attemptFixture, a, attemptProject, 2, 2))
			admissionSQL(t, f.attemptFixture, damage, a.ID)

			if _, _, err := f.e.availableCLIAccount(t.Context(), f.store.DB(), f.e.capabilities["test-capability"], false, time.Now(), attemptProject); err != nil {
				t.Fatal("one unreadable answer stopped the whole login", err)
			}
			if next, err := f.e.StartAttempt(t.Context(), attemptProject, damaged.ID); err == nil || next.ID != "" {
				t.Fatal("a request with an unreadable answer started", next, err)
			}
			moved, _ := f.queued(t, 4)
			if b := f.claim(t, moved); b.ID == "" {
				t.Fatal("another PR did not start")
			}
			f.e.reportUnreadable(t.Context())
			if len(faults) != 1 || !strings.Contains(faults[refiledSubject], "filed it again") {
				t.Fatal("the unreadable row was not reported for its PR alone", faults)
			}
		})
	}
}

func TestUnreadableRecordHoldsOnlyItsPRInAWalk(t *testing.T) {
	f := newTurnFixture(t, "cli", 2, 4)
	faults := f.recordFaults()
	plans := []SourcePlan{}
	for _, n := range []int64{2, 4} {
		p := f.pull(n)
		plans = append(plans, SourcePlan{Repository: reviewprovider.Repository{ID: 801, FullName: "owner/repo", DefaultBranch: "main"}, Pull: p, ParentSHA: p.BaseSHA, ObservedAt: stamp()})
	}
	admissionSQL(t, f.attemptFixture, `INSERT INTO review_pull_scheduling(project_id,pull_number,revision,paused,reason,actor_id,updated_at) VALUES(?,2,1,0,'','not an id!',?)`, attemptProject, stamp())
	f.e.planNow.Store(true)
	if !f.plan(t) {
		t.Fatal("an unreadable PR stopped planning for the others")
	}
	read := f.store.BackgroundRead(t.Context(), func(ctx context.Context, tx *sql.Tx) error {
		got, err := f.e.evaluateNextReview(ctx, tx, Run{ProjectID: attemptProject, Channel: "cli"}, 801, plans, true)
		if err != nil || got.state != "ready" || got.plan.Pull.Number != 4 {
			t.Fatal("an unreadable PR stopped the PR after it", got, err)
		}
		return nil
	})
	if read != nil {
		t.Fatal(read)
	}
	faults.only(t, f.e, "2")
}

func TestStoredRecordRefusedLeavesFailedStorageAlone(t *testing.T) {
	for _, err := range []error{nil, context.DeadlineExceeded, sql.ErrConnDone, errors.New("disk I/O error"), core.Fail("overloaded", "", 503), conflict()} {
		if storedRecordRefused(err) {
			t.Fatal("not an unreadable row", err)
		}
		got := refusedLocally(func(context.Context, *sql.Tx) error { return err })(t.Context(), nil)
		if got != err {
			t.Fatal("changed an ordinary failure", got)
		}
	}
	for _, err := range []error{waitUnavailable(), allowanceUnavailable(), schedulingUnavailable(), core.Fail("not_found", "", 404)} {
		if !storedRecordRefused(err) || !automaticProjectRefused(refusedLocally(func(context.Context, *sql.Tx) error { return err })(t.Context(), nil)) {
			t.Fatal("an unreadable row looked like failed storage", err)
		}
	}
}

// A row that names no request must not end the selection worker, which would
// restart the service.
func TestUnreadableSharedRowKeepsSelectionWorkerRunning(t *testing.T) {
	f := newTurnFixture(t, "cli", 2)
	reported := make(chan string, 4)
	WithRecordFaultReporter(func(_ context.Context, subject, _ string) error { reported <- subject; return nil })(f.e)
	f.e.runRunning.Store(false)
	admissionSQL(t, f.attemptFixture, `UPDATE review_scheduling SET actor_id='not an id!' WHERE project_id=?`, attemptProject)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done, err := f.e.StartReviewRuns(ctx, map[string]TargetReader{"test-capability": &refreshTestReader{}})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		t.Fatal("one unreadable row ended the worker", err)
	case <-reported:
	case <-time.After(20 * time.Second):
		t.Fatal("the unreadable row was not reported")
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestUnreadableRecordMarksOnlyItsOwnQueueRow(t *testing.T) {
	f := newTurnFixture(t, "cli", 2, 4)
	faults := f.recordFaults()
	damaged := f.ask(t, 2)
	f.ask(t, 4)
	admissionSQL(t, f.attemptFixture, `UPDATE review_operations SET reason='source_rate_limit_wait' WHERE id=?`, damaged.ID)
	scope := f.scope(t, attemptProject, f.writer, false)
	if _, err := f.e.readRoundProgress(t.Context(), scope, []int64{2, 4}, roundProgressView{stages: true, sourceRetry: true}); err == nil {
		t.Fatal("a reader that cannot show the mark was not told")
	}
	got, err := f.e.readRoundProgress(t.Context(), scope, []int64{2, 4}, roundProgressView{stages: true, sourceRetry: true, unreadable: true})
	if err != nil || len(got.Items) != 2 {
		t.Fatal(got, err)
	}
	if bad := got.Items[0]; !bad.Unreadable || bad.Channels == nil || len(bad.Channels) != 0 {
		t.Fatal("the unreadable PR is not marked", bad)
	}
	if good := got.Items[1]; good.Unreadable || len(good.Channels) != 2 || good.Channels[1].Pending != 1 {
		t.Fatal("another PR lost its status", good)
	}
	faults.only(t, f.e, "2")
}
