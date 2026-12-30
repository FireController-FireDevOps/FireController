package reviewexec

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/opvars"
	"github.com/FireController-FireDevOps/FireController/internal/settingsmodel"
)

// Full CI on review close looks only at queued PRs whose reviews closed (or
// that it labelled), asks for one rerun per exact head, and reports a run it
// cannot start to the PR's owner.
func TestFullCIOnReviewClose(t *testing.T) {
	f := queueEnrollmentFixture(t)
	configureQueue(t, f, 0, 2, 4, 6)
	pulls := publishQueueTopology(t, f)
	t.Cleanup(func() {
		restacks.mu.Lock()
		clear(fullCI.last)
		clear(fullCI.labelled)
		restacks.mu.Unlock()
	})
	var looked []FullCITarget
	outcome := FullCIOutcome{Outcome: "waiting", State: "pending"}
	var failure error
	f.e.SetFullCIRunner("test-capability", func(_ context.Context, target FullCITarget) (FullCIOutcome, error) {
		looked = append(looked, target)
		return outcome, failure
	})
	pass := func() []FullCITarget {
		t.Helper()
		looked = nil
		f.e.fullCIPass(t.Context(), io.Discard)
		return looked
	}
	forget := func() {
		restacks.mu.Lock()
		for key, record := range fullCI.last {
			record.at = time.Time{}
			fullCI.last[key] = record
		}
		restacks.mu.Unlock()
	}

	// Off until all three settings are set.
	for _, key := range []string{"settings.review.full_ci_workflow", "settings.review.full_ci_label"} {
		setFullCISetting(t, f, key, map[string]string{"settings.review.full_ci_workflow": "ci.yml", "settings.review.full_ci_label": "full-ci"}[key])
	}
	closeLanes(t, f, 4)
	if got := pass(); len(got) != 0 {
		t.Fatalf("pass ran without the status setting: %+v", got)
	}
	setFullCISetting(t, f, "settings.review.full_ci_status", "Full CI")

	// Only the PR whose reviews closed is looked at, and asked to rerun, even
	// when a saved record of the PR before it can't be read.
	var reported []string
	WithRecordFaultReporter(func(_ context.Context, subject, _ string) error { reported = append(reported, subject); return nil })(f.e)
	admissionSQL(t, f, `UPDATE review_round_changes SET body_json='{}' WHERE project_id=? AND pull_number=2`, attemptProject)
	got := pass()
	f.e.reportUnreadable(t.Context())
	if len(reported) != 1 || reported[0] != "review_record_unreadable/"+attemptProject+"/2" {
		t.Fatalf("the unreadable record was not reported once for its PR: %v", reported)
	}
	if len(got) != 1 || got[0].PullNumber != 4 || got[0].Head != pulls[4].HeadSHA || !got[0].ReviewsClosed || !got[0].Rerun ||
		got[0].Workflow != "ci.yml" || got[0].Label != "full-ci" || got[0].Status != "Full CI" {
		t.Fatalf("first pass: %+v", got)
	}
	// Not again before the recheck is due.
	if got := pass(); len(got) != 0 {
		t.Fatalf("rechecked too soon: %+v", got)
	}

	// A refusal is retried, and after two hours reaches the PR's owner.
	forget()
	failure = fmt.Errorf("provider_unauthorized")
	pass()
	restacks.mu.Lock()
	key := fullCIKey(attemptProject, 4, pulls[4].HeadSHA, "Full CI")
	record := fullCI.last[key]
	record.eligibleSince = time.Now().Add(-3 * time.Hour)
	fullCI.last[key] = record
	restacks.mu.Unlock()
	blocked := fullCIBlocked(time.Now())
	if len(blocked) != 1 || blocked[0].PullNumber != 4 || blocked[0].Reason != "full_ci_not_started" ||
		!strings.Contains(blocked[0].RestackConflict, "GitHub refused: provider_unauthorized") {
		t.Fatalf("blocked: %+v", blocked)
	}

	// Started once: later looks only wait, never rerun the same head again.
	failure = nil
	outcome = FullCIOutcome{Outcome: "started", State: "pending"}
	forget()
	if got := pass(); len(got) != 1 || !got[0].Rerun {
		t.Fatalf("start pass: %+v", got)
	}
	if len(fullCIBlocked(time.Now())) != 0 {
		t.Fatal("a started run is still reported as not started")
	}
	outcome = FullCIOutcome{Outcome: "waiting", State: "pending"}
	forget()
	if got := pass(); len(got) != 1 || got[0].Rerun || !got[0].Labelled {
		t.Fatalf("after start: %+v", got)
	}

	// Once the status reports, the label comes off and the head is done.
	outcome = FullCIOutcome{Outcome: "unlabelled", State: "success"}
	forget()
	pass()
	forget()
	if got := pass(); len(got) != 0 {
		t.Fatalf("finished head looked at again: %+v", got)
	}
	if len(fullCIBlocked(time.Now())) != 0 {
		t.Fatal("a reported head is still blocked")
	}

	// A further set is looked at on its own, keyed by its status: the first
	// set's finished head does not stop it, and it gets its own rerun.
	setFullCISetting(t, f, settingsmodel.FullCIMore, `[{"workflow":"smoke.yml","label":"run-smoke","status":"PR Smoke"},{"workflow":"other.yml","label":"full-ci","status":"Other"}]`)
	outcome = FullCIOutcome{Outcome: "started", State: "pending"}
	forget()
	got = pass()
	if len(got) != 1 || got[0].PullNumber != 4 || got[0].Workflow != "smoke.yml" || got[0].Label != "run-smoke" ||
		got[0].Status != "PR Smoke" || !got[0].Rerun || got[0].Labelled {
		t.Fatalf("further set (the one repeating the first set's label is left out): %+v", got)
	}
	outcome = FullCIOutcome{Outcome: "waiting", State: "pending"}
	forget()
	if got := pass(); len(got) != 1 || got[0].Status != "PR Smoke" || got[0].Rerun || !got[0].Labelled {
		t.Fatalf("further set after its start: %+v", got)
	}
	// Overdue sets on one head make one entry for the PR's owner.
	restacks.mu.Lock()
	for _, status := range []string{"Full CI", "PR Smoke"} {
		k := fullCIKey(attemptProject, 4, pulls[4].HeadSHA, status)
		r := fullCI.last[k]
		r.outcome, r.startedAt = "waiting", time.Now().Add(-5*time.Hour)
		fullCI.last[k] = r
	}
	restacks.mu.Unlock()
	blocked = fullCIBlocked(time.Now())
	if len(blocked) != 1 || !strings.Contains(blocked[0].RestackConflict, "(Full CI)") || !strings.Contains(blocked[0].RestackConflict, "(PR Smoke)") {
		t.Fatalf("overdue sets: %+v", blocked)
	}
}

func TestFullCIMoreValidates(t *testing.T) {
	d, ok := settingsmodel.Lookup(settingsmodel.FullCIMore)
	if !ok {
		t.Fatal("full_ci_more is not registered")
	}
	for value, want := range map[string]bool{
		"": true,
		`[{"workflow":"smoke.yml","label":"run-smoke","status":"PR Smoke"}]`: true,
		`[]`: false,
		`[{"workflow":"../smoke.yml","label":"run-smoke","status":"PR Smoke"}]`:                         false,
		`[{"workflow":"smoke.yml","label":"","status":"PR Smoke"}]`:                                     false,
		`[{"workflow":"smoke.yml","label":"run-smoke","status":"PR Smoke","extra":1}]`:                  false,
		`[{"workflow":"a.yml","label":"x","status":"A"},{"workflow":"b.yml","label":"x","status":"B"}]`: false,
		`[{"workflow":"a.yml","label":"x","status":"A"},{"workflow":"b.yml","label":"y","status":"A"}]`: false,
		`[{"workflow":"smoke.yml","label":"run-smoke","status":"PR Smoke"}] []`:                         false,
	} {
		if got := d.ValidValue(value); got != want {
			t.Errorf("%q valid=%v, want %v", value, got, want)
		}
	}
}

func TestFullCISettingsValidate(t *testing.T) {
	for key, cases := range map[string]map[string]bool{
		settingsmodel.FullCIWorkflow: {"ci.yml": true, "": true, "../ci.yml": false, "ci": false},
		settingsmodel.FullCILabel:    {"full-ci": true, "": true, " full-ci": false, strings.Repeat("x", 101): false},
		settingsmodel.FullCIStatus:   {"Full CI": true, "Full CI\n": false},
	} {
		d, ok := settingsmodel.Lookup(key)
		if !ok {
			t.Fatalf("%s is not registered", key)
		}
		for value, want := range cases {
			if got := d.ValidValue(value); got != want {
				t.Errorf("%s=%q valid=%v, want %v", key, value, got, want)
			}
		}
	}
}

func setFullCISetting(t *testing.T, f *attemptFixture, key, value string) {
	t.Helper()
	mux := http.NewServeMux()
	opvars.Register(mux, f.store)
	body := fmt.Sprintf(`{"scope":"project","value":%q,"expected_revision":0}`, value)
	req := httptest.NewRequest(http.MethodPut, "/api/v1/projects/"+attemptProject+"/settings/"+key, strings.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+f.admin)
	req.Header.Set("Idempotency-Key", "full-ci-"+key)
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, req)
	if w.Code != 200 {
		t.Fatalf("set %s: %d %s", key, w.Code, w.Body.String())
	}
}

func closeLanes(t *testing.T, f *attemptFixture, number int64) {
	t.Helper()
	for _, name := range []string{"cli", "hosted"} {
		rev := int64(1)
		if _, err := f.e.ConfigureRoundControl(t.Context(), f.scope(t, attemptProject, f.writer, false), fmt.Sprintf("close-%s-%d", name, number), number, name, RoundControlRequest{ExpectedRevision: &rev, Action: "close"}); err != nil {
			t.Fatal(err)
		}
	}
}

func fullCIQueueFixture(t *testing.T, queue ...int64) (*attemptFixture, func() []FullCITarget) {
	t.Helper()
	f := queueEnrollmentFixture(t)
	configureQueue(t, f, 0, queue...)
	setFullCISetting(t, f, settingsmodel.FullCIWorkflow, "ci.yml")
	setFullCISetting(t, f, settingsmodel.FullCILabel, "full-ci")
	setFullCISetting(t, f, settingsmodel.FullCIStatus, "Full CI")
	t.Cleanup(func() {
		restacks.mu.Lock()
		defer restacks.mu.Unlock()
		clear(fullCI.last)
		clear(fullCI.labelled)
		delete(fullCINextPosition, attemptProject)
	})
	var calls []FullCITarget
	f.e.SetFullCIRunner("test-capability", func(_ context.Context, target FullCITarget) (FullCIOutcome, error) {
		calls = append(calls, target)
		return FullCIOutcome{Outcome: "not_pending"}, nil
	})
	return f, func() []FullCITarget {
		calls = nil
		var diag strings.Builder
		f.e.fullCIPass(t.Context(), &diag)
		if diag.Len() != 0 {
			t.Fatal(diag.String())
		}
		return calls
	}
}

func TestFullCIExcludesRemovedPR(t *testing.T) {
	f, pass := fullCIQueueFixture(t, 2, 4, 6)
	publishQueueTopology(t, f)
	closeLanes(t, f, 4)
	closeLanes(t, f, 6)
	removeFromQueue(t, f, attemptProject, 4, "defunct")
	if calls := pass(); len(calls) != 1 || calls[0].PullNumber != 6 {
		t.Fatalf("wanted only enrolled PR 6, got %+v", calls)
	}
}

func TestFullCIReachesLaterOpenPR(t *testing.T) {
	var queue []int64
	for n := int64(1); n <= 101; n++ {
		queue = append(queue, n)
	}
	f, pass := fullCIQueueFixture(t, queue...)
	admissionSQL(t, f, `UPDATE review_pull_versions SET state='open',head_sha=printf('%040d',number) WHERE project_id=?`, attemptProject)
	closeLanes(t, f, 101)
	if got := pass(); len(got) != 0 {
		t.Fatalf("first pass must remain bounded: %+v", got)
	}
	if got := pass(); len(got) != 1 || got[0].PullNumber != 101 {
		t.Fatalf("missed later open PR: %+v", got)
	}
	closeLanes(t, f, 1)
	if got := pass(); len(got) != 1 || got[0].PullNumber != 1 {
		t.Fatalf("did not wrap: %+v", got)
	}
}

func TestFullCIRerunRefusalKeepsLabelForCleanup(t *testing.T) {
	f, pass := fullCIQueueFixture(t, 2, 4, 6)
	pulls := publishQueueTopology(t, f)
	closeLanes(t, f, 4)
	target := FullCITarget{ProjectID: attemptProject, PullNumber: 4, Head: pulls[4].HeadSHA, Status: "Full CI", Label: "full-ci", ReviewsClosed: true, Rerun: true}
	f.e.recordFullCI(fullCICandidate{target: target}, FullCIOutcome{Outcome: "waiting", State: "pending"}, fmt.Errorf("refused"), io.Discard)
	restacks.mu.Lock()
	key := fullCIKey(attemptProject, 4, target.Head, target.Status)
	record := fullCI.last[key]
	record.at = time.Time{}
	fullCI.last[key] = record
	restacks.mu.Unlock()
	if calls := pass(); len(calls) != 1 || !calls[0].Labelled || !calls[0].Rerun {
		t.Fatalf("lost label or retry: %+v", calls)
	}
}

func TestFullCIReopenStopsOverdueNotice(t *testing.T) {
	f, _ := fullCIQueueFixture(t, 2)
	target := FullCITarget{ProjectID: attemptProject, PullNumber: 2, Head: strings.Repeat("a", 40), Status: "Full CI", Label: "full-ci"}
	c := fullCICandidate{target: target}
	f.e.recordFullCI(c, FullCIOutcome{Outcome: "started", State: "pending"}, nil, io.Discard)
	overdue := time.Now().Add(5 * time.Hour)
	if len(fullCIBlocked(overdue)) != 1 {
		t.Fatal("missing overdue report before reopening")
	}
	f.e.recordFullCI(c, FullCIOutcome{Outcome: "unlabelled", State: "pending"}, nil, io.Discard)
	if got := fullCIBlocked(overdue); len(got) != 0 {
		t.Fatalf("reopened PR still reported: %+v", got)
	}
	restacks.mu.Lock()
	defer restacks.mu.Unlock()
	if fullCI.last[fullCIKey(attemptProject, 2, target.Head, target.Status)].startedAt.IsZero() {
		t.Fatal("lost rerun guard")
	}
}

func TestFullCIMissingRunKeepsLabelAndExplainsComparison(t *testing.T) {
	f, _ := fullCIQueueFixture(t, 2)
	target := FullCITarget{ProjectID: attemptProject, PullNumber: 2, Head: strings.Repeat("a", 40), Status: "Full CI", Label: "full-ci", ReviewsClosed: true, Rerun: true}
	f.e.recordFullCI(fullCICandidate{target: target}, FullCIOutcome{Outcome: "no_run", State: "pending"}, nil, io.Discard)
	if got := fullCIBlocked(time.Now()); len(got) != 0 {
		t.Fatalf("warned before the existing deadline: %+v", got)
	}
	got := fullCIBlocked(time.Now().Add(3 * time.Hour))
	if len(got) != 1 || got[0].Reason != "full_ci_not_started" {
		t.Fatalf("missing comparison notice: %+v", got)
	}
	for _, phrase := range []string{"current head and base", "Push a new commit", "workflow runs on base changes", "retarget the PR to another branch and straight back"} {
		if !strings.Contains(got[0].RestackConflict, phrase) {
			t.Errorf("missing %q from %s", phrase, got[0].RestackConflict)
		}
	}
	restacks.mu.Lock()
	defer restacks.mu.Unlock()
	if fullCI.labelled[fullCIPullKey(target.ProjectID, 2, target.Label)] != target.Head || !fullCI.last[fullCIKey(target.ProjectID, 2, target.Head, target.Status)].startedAt.IsZero() {
		t.Fatal("lost the label or consumed the rerun")
	}
}
