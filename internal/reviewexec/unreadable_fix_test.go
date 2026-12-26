package reviewexec

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

type fixFixture struct{ *attemptFixture }

func newFixFixture(t *testing.T) fixFixture {
	t.Helper()
	f := roundFixture(t)
	seedOpenPull(t, f, attemptProject, 2, strings.Repeat("a", 40), "main")
	admissionSQL(t, f, `INSERT INTO workers(project_id,id,name) VALUES(?1,'fix-lead','Lead'),(?1,'fix-builder','Builder')`, attemptProject)
	admissionSQL(t, f, `INSERT INTO project_roles(project_id,role,worker_id,revision,actor_id,updated_at) VALUES(?,'coordinator','fix-lead',1,'test','2026-12-24T00:00:00Z')`, attemptProject)
	return fixFixture{f}
}

// damage writes past the table's own checks, as a broken disk would.
func (f fixFixture) damage(t *testing.T, statement string, args ...any) {
	t.Helper()
	conn, err := f.store.DB().Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	for _, step := range []struct {
		query string
		args  []any
	}{{`PRAGMA ignore_check_constraints=ON`, nil}, {statement, args}, {`PRAGMA ignore_check_constraints=OFF`, nil}} {
		if _, err := conn.ExecContext(t.Context(), step.query, step.args...); err != nil {
			t.Fatal(step.query, err)
		}
	}
}

func (f fixFixture) holds(t *testing.T) []RecordHold {
	t.Helper()
	r := httptest.NewRequest(http.MethodGet, "/api/v1/projects/"+attemptProject+"/reviews/record-holds", nil)
	r.Header.Set("Authorization", "Bearer "+f.writer)
	r.Header.Set("X-FC-Worker", "fix-lead")
	w := httptest.NewRecorder()
	f.serveReview(w, r)
	var page struct {
		Items            []RecordHold `json:"items"`
		CoordinatorAsked bool         `json:"coordinator_asked"`
		CanFix           bool         `json:"can_fix"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &page); err != nil || w.Code != http.StatusOK || len(page.Items) > 0 && (!page.CoordinatorAsked || !page.CanFix) {
		t.Fatal(w.Code, w.Body.String(), err)
	}
	return page.Items
}

func (f fixFixture) only(t *testing.T, record string) RecordHold {
	t.Helper()
	holds := f.holds(t)
	if len(holds) != 1 || holds[0].Record != record || holds[0].Problem == "" || len(holds[0].Actions) == 0 {
		t.Fatalf("want one %s hold, got %+v", record, holds)
	}
	return holds[0]
}

func (f fixFixture) fix(t *testing.T, worker, key string, request recordFixRequest) (int, string) {
	t.Helper()
	body, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest(http.MethodPost, "/api/v1/projects/"+attemptProject+"/reviews/record-holds/fix", strings.NewReader(string(body)))
	r.Header.Set("Authorization", "Bearer "+f.writer)
	r.Header.Set("X-FC-Worker", worker)
	r.Header.Set("Idempotency-Key", key)
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	f.serveReview(w, r)
	return w.Code, w.Body.String()
}

// choose takes one choice as the coordinator and proves that the hold is gone,
// that the damaged record was kept, and that an old token no longer works.
func (f fixFixture) choose(t *testing.T, hold RecordHold, action string, left *int64) {
	t.Helper()
	request := recordFixRequest{PullNumber: hold.PullNumber, Token: hold.Token, Action: action, Reason: "Checked by hand.", ReviewsLeft: left}
	if status, body := f.fix(t, "fix-builder", "builder-"+action, request); status != http.StatusForbidden || !strings.Contains(body, "record_fix_forbidden") {
		t.Fatal("an ordinary worker was allowed", status, body)
	}
	unexplained := request
	unexplained.Reason = " "
	if status, body := f.fix(t, "fix-lead", "silent-"+action, unexplained); status != http.StatusBadRequest {
		t.Fatal("no reason was needed", status, body)
	}
	changed := request
	changed.Token = strings.Repeat("0", 64)
	if status, body := f.fix(t, "fix-lead", "changed-"+action, changed); status != http.StatusConflict || !strings.Contains(body, "record_hold_changed") {
		t.Fatal("an old token was accepted", status, body)
	}
	for range 2 { // The second one is a retry with the same key.
		if status, body := f.fix(t, "fix-lead", "lead-"+action, request); status != http.StatusOK || !strings.Contains(body, `"worker_id":"fix-lead"`) {
			t.Fatal(status, body)
		}
	}
	if holds := f.holds(t); len(holds) != 0 {
		t.Fatalf("still held after %s: %+v", action, holds)
	}
	var fixes int
	var kept, reason, worker string
	if err := f.store.DB().QueryRow(`SELECT count(*),max(kept_json),max(reason),max(worker_id) FROM review_record_fixes WHERE action=?`, action).Scan(&fixes, &kept, &reason, &worker); err != nil ||
		fixes != 1 || len(kept) < 3 || reason != "Checked by hand." || worker != "fix-lead" {
		t.Fatal("the choice or the damaged record was not kept once", fixes, kept, reason, worker, err)
	}
	if status, body := f.fix(t, "fix-lead", "late-"+action, request); status != http.StatusConflict {
		t.Fatal("the same choice worked twice", status, body)
	}
}

func (f fixFixture) read(t *testing.T, work func(context.Context, *sql.Tx) error) {
	t.Helper()
	if err := f.e.readAdmission(t.Context(), work); err != nil {
		t.Fatal(err)
	}
}

func (f fixFixture) rounds(t *testing.T) (c RoundControl) {
	t.Helper()
	f.read(t, func(ctx context.Context, tx *sql.Tx) error {
		record, err := readRoundRecord(ctx, tx, attemptProject, 2, "cli")
		c = record.RoundControl
		if err != nil {
			return err
		}
		return ValidateRoundSnapshot(ctx, tx) // What a backup checks.
	})
	return c
}

func TestLostLimitIsAskedForOnlyWhenHistoryHasNone(t *testing.T) {
	f := newFixFixture(t)
	roundGrant(t, f.attemptFixture, 2, "cli", 0, 0, 3, "first")
	a, evidence := roundCapture(t, f.attemptFixture, 0, true)
	roundRejectAndFinalize(t, f.attemptFixture, a, evidence, 0)

	// The history still has the limit, so nobody is asked.
	f.damage(t, `UPDATE review_round_controls SET maximum='lost'`)
	if hold := f.only(t, recordRounds); !hold.SettlesByItself || hold.Used != 1 {
		t.Fatalf("%+v", hold)
	}
	f.e.settleUnreadable(t.Context())
	if holds := f.holds(t); len(holds) != 0 {
		t.Fatalf("%+v", holds)
	}
	if c := f.rounds(t); c.Used != 1 || c.Maximum != 3 || c.Closed {
		t.Fatalf("the limit was not worked out again: %+v", c)
	}

	f.damage(t, `UPDATE review_round_controls SET maximum='lost'`)
	f.damage(t, `UPDATE review_round_changes SET body_json='{}'`)
	hold := f.only(t, recordRounds)
	if hold.SettlesByItself || !strings.Contains(hold.Problem, "how many CLI reviews are left") {
		t.Fatalf("%+v", hold)
	}
	left := int64(2)
	f.choose(t, hold, fixSetRounds, &left)
	if c := f.rounds(t); c.Used != 1 || c.Maximum != 3 || c.Closed {
		t.Fatalf("the PR did not get two more: %+v", c)
	}

	f.damage(t, `UPDATE review_round_controls SET maximum='lost'`)
	f.damage(t, `UPDATE review_round_changes SET body_json='{}'`)
	none := int64(0)
	hold = f.only(t, recordRounds)
	if status, body := f.fix(t, "fix-lead", "none", recordFixRequest{PullNumber: 2, Token: hold.Token, Action: fixSetRounds, Reason: "Enough.", ReviewsLeft: &none}); status != http.StatusOK {
		t.Fatal(status, body)
	}
	if c := f.rounds(t); !c.Closed {
		t.Fatalf("none left did not close the lane: %+v", c)
	}
}

func TestLostPauseIsChosenAgain(t *testing.T) {
	for action, paused := range map[string]bool{fixKeepPaused: true, fixResume: false} {
		t.Run(action, func(t *testing.T) {
			f := newFixFixture(t)
			zero, on := int64(0), true
			if _, err := f.e.ConfigurePullScheduling(t.Context(), f.scope(t, attemptProject, f.admin, true), "pause", 2, PullSchedulingRequest{ExpectedRevision: &zero, Paused: &on, Reason: "Waiting"}); err != nil {
				t.Fatal(err)
			}
			f.damage(t, `UPDATE review_pull_scheduling SET paused='lost'`)
			f.choose(t, f.only(t, recordPause), action, nil)
			f.read(t, func(ctx context.Context, tx *sql.Tx) error {
				got, err := readPullScheduling(ctx, tx, attemptProject, 2)
				if err == nil && got.Paused != paused {
					t.Fatalf("%+v", got)
				}
				if err != nil {
					return err
				}
				return ValidateSchedulingSnapshot(ctx, tx)
			})
		})
	}
}

func TestLostSettingsAreSavedAgain(t *testing.T) {
	f := newFixFixture(t)
	f.configure(t, attemptProject, "test-capability", 1, false)
	f.damage(t, `UPDATE review_execution_config SET body_json='{' WHERE project_id=? AND revision=2`, attemptProject)
	hold := f.only(t, recordSettings)
	if hold.PullNumber != 0 {
		t.Fatalf("%+v", hold)
	}
	f.choose(t, hold, fixSaveSettings, nil)
	f.read(t, func(ctx context.Context, tx *sql.Tx) error {
		c, revision, err := readConfiguration(ctx, tx, attemptProject)
		if err == nil && (revision != 3 || len(c.Queue) != 2) {
			t.Fatalf("%d %+v", revision, c)
		}
		return err
	})
}

// A damaged review must not stop the service or other reviews, and asks for
// someone only when neither our process nor GitHub can settle it.
func TestDamagedRunningReviewIsTreatedAsEnded(t *testing.T) {
	for name, uncertain := range map[string]bool{"running": false, "connection dropped": true} {
		t.Run(name, func(t *testing.T) {
			f := newFixFixture(t)
			a := f.start(t, attemptProject, f.enqueue(t, attemptProject, "damaged", "hosted", 2, 1))
			a, err := f.e.Admit(t.Context(), attemptProject, a.ID, a.Revision, attemptAnchor(attemptProject, 2), "exact-hosted-intent")
			if err != nil {
				t.Fatal(err)
			}
			if uncertain {
				if a, err = f.e.Advance(t.Context(), attemptProject, a.ID, a.Revision, "uncertain", "hosted_request_unconfirmed", ""); err != nil {
					t.Fatal(err)
				}
			}
			f.damage(t, `UPDATE review_execution_attempts SET anchor_json='{' WHERE id=?`, a.ID)
			if err := f.e.RecoverInterrupted(t.Context()); err != nil {
				t.Fatal("a damaged review stopped the start", err)
			}
			if hold := f.only(t, recordRunning); !hold.SettlesByItself {
				t.Fatalf("asked before GitHub could tell: %+v", hold)
			}
			admissionSQL(t, f.attemptFixture, `UPDATE review_operations SET updated_at=? WHERE id=?`, time.Now().Add(-3*time.Hour).UTC().Format(time.RFC3339Nano), a.OperationID)
			hold := f.only(t, recordRunning)
			if hold.SettlesByItself {
				t.Fatalf("nobody was asked: %+v", hold)
			}
			f.choose(t, hold, fixTreatAsEnded, nil)
			if n := attemptCount(t, f.store, `SELECT count(*) FROM review_execution_reservations`); n != 0 {
				t.Fatal("the ended review still holds its slot", n)
			}
			var state string
			if err := f.store.DB().QueryRow(`SELECT state FROM review_operations WHERE id=?`, a.OperationID).Scan(&state); err != nil || state != "cancelled" {
				t.Fatal(state, err)
			}
			f.start(t, attemptProject, f.enqueue(t, attemptProject, "next", "cli", 2, 1))
		})
	}
}

// Findings sent to a PR never stop its reviews, and hold its merge until
// someone has checked exactly the damaged ones.
func TestLostFindingsHoldOnlyTheMerge(t *testing.T) {
	f := newFixFixture(t)
	setIncomingRouteReviewHold(t, f.attemptFixture, true)
	lose := func(route string) {
		f.damage(t, `INSERT INTO review_route_policy_invalidations(project_id,target_pull_number,route_id) VALUES(?,2,?)`, attemptProject, route)
	}
	merge := func() (err error) {
		f.read(t, func(ctx context.Context, tx *sql.Tx) error {
			_, _, err = incomingRoutePolicyFacts(ctx, tx, attemptProject, 2)
			return nil
		})
		return err
	}
	lose("route-one")
	f.enqueue(t, attemptProject, "past-lost-findings", "cli", 2, 1)
	if merge() == nil {
		t.Fatal("the merge passed over lost findings")
	}
	f.choose(t, f.only(t, recordFindings), fixFindingsChecked, nil)
	if err := merge(); err != nil {
		t.Fatal("checked findings still hold the merge", err)
	}
	lose("route-two")
	if merge() == nil {
		t.Fatal("new damage passed with the old check")
	}
	f.only(t, recordFindings)
}

func TestLostResultWithoutReviewsLeftAsksForOneMore(t *testing.T) {
	f := newFixFixture(t)
	roundGrant(t, f.attemptFixture, 2, "cli", 0, 0, 1, "first")
	a, evidence := roundCapture(t, f.attemptFixture, 0, true)
	roundRejectAndFinalize(t, f.attemptFixture, a, evidence, 0)
	f.damage(t, `UPDATE review_execution_evidence SET body_json='{}' WHERE id=?`, evidence)
	hold := f.only(t, recordResult)
	none, one := int64(0), int64(1)
	if status, body := f.fix(t, "fix-lead", "none", recordFixRequest{PullNumber: 2, Token: hold.Token, Action: fixSetRounds, Reason: "None.", ReviewsLeft: &none}); status != http.StatusBadRequest {
		t.Fatal("no review could replace the lost one", status, body)
	}
	f.choose(t, hold, fixSetRounds, &one)
	f.read(t, func(ctx context.Context, tx *sql.Tx) error {
		record, err := readRoundRecord(ctx, tx, attemptProject, 2, "cli")
		if err != nil {
			return err
		}
		if record.Used != 1 || record.Maximum != 2 {
			t.Fatalf("%+v", record)
		}
		return ValidateRoundSnapshot(reportedPull(ctx), tx)
	})
	requireStrictProgressRefusal(t, f.attemptFixture, "cli")
}

func TestUnreadableReportClearsOnlyWhatIsClean(t *testing.T) {
	f := newFixFixture(t)
	pull, whole := UnreadableReview{ProjectID: attemptProject, PullNumber: 2}, UnreadableReview{ProjectID: attemptProject}
	subjects := []string{pull.Subject(), whole.Subject(), "something_else"}
	clean := func() int {
		t.Helper()
		report, err := f.e.ReportUnreadable(t.Context(), subjects)
		if err != nil {
			t.Fatal(err)
		}
		return len(report.Clean)
	}
	if clean() != 0 {
		t.Fatal("cleared right after a start")
	}
	f.e.sweepStarted = time.Now().Add(-time.Hour)
	if n := clean(); n != 2 {
		t.Fatal("clean PRs were not cleared", n)
	}
	f.e.noteUnreadable(attemptProject, 2, "", waitUnavailable())
	if n := clean(); n != 1 {
		t.Fatal("a PR with a recent unreadable record was cleared", n)
	}
}

func TestDamagedPreparingReviewEndsItsWorkspaceAttemptWhenRequeued(t *testing.T) {
	f := attemptProjectionFixture(t, true)
	a := f.start(t, attemptProject, f.enqueue(t, attemptProject, "unsent", "cli", 2, 1))
	if _, shown := projectedAttempt(t, f, a); shown.State != "preparing" {
		t.Fatal(shown)
	}
	fixFixture{f}.damage(t, `UPDATE review_execution_attempts SET revision=-1 WHERE id=?`, a.ID)
	holds, err := f.e.RecordHolds(t.Context(), attemptProject)
	if err != nil || len(holds) != 1 || !holds[0].settles {
		t.Fatal(holds, err)
	}
	if ended, err := f.e.endByItself(t.Context(), holds[0]); !ended || err != nil {
		t.Fatal(ended, err)
	}
	if attemptCount(t, f.store, `SELECT count(*) FROM review_operations WHERE id=? AND state='queued' AND attempt_id=''`, a.OperationID) != 1 {
		t.Fatal("unsent operation not returned")
	}
	if _, shown := projectedAttempt(t, f, a); shown.State != "cancelled" || shown.FinishedAt == "" {
		t.Fatal(shown)
	}
}
