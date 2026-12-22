package reviewexec

import (
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
)

// An open wait that will return the settled result needs no message. One whose
// verdict differs (a review gate holds it open) or that waits for a change does.
func TestOpenCIWaitersSplitByWhatTheWaitReturns(t *testing.T) {
	options, _ := lifecycleOptions([]LifecycleSyncOptions{{Now: time.Now}})
	s := newLifecycleSchedule(options)
	head := strings.Repeat("a", 40)
	watch := func(worker string, target CIWatchTarget) {
		s.watchers[&ciWatchSubscription{scope: core.Scope{ProjectID: attemptProject, WorkerID: worker}, targets: []CIWatchTarget{target}}] = true
	}
	if s.watchers == nil {
		s.watchers = map[*ciWatchSubscription]bool{}
	}
	watch("plain", CIWatchTarget{PullNumber: 42, HeadSHA: head})
	watch("rearmed", CIWatchTarget{PullNumber: 42, HeadSHA: head, AfterObservationKey: "key"})
	watch("other-head", CIWatchTarget{PullNumber: 42, HeadSHA: strings.Repeat("b", 40)})
	watch("", CIWatchTarget{PullNumber: 42, HeadSHA: head})
	s.recordCIAnswers(core.Scope{ProjectID: attemptProject, WorkerID: "just-told"}, CIWatchResult{Targets: []CIWatchItem{{CIWatchTarget: CIWatchTarget{PullNumber: 42}, State: "failed", ObservedHeadSHA: head}}})
	target := lifecycleTarget{project: attemptProject, number: 42}
	o := sourceCITestObservation(reviewprovider.CITarget{Repository: "owner/repository", RepositoryID: 801, PullNumber: 42, HeadSHA: head, BaseSHA: strings.Repeat("c", 40), BaseRef: "main"}, "failed")
	split := func(settled string) (a, w []string) {
		a, w = s.openCIWaiters(target, o, settled)
		slices.Sort(a)
		slices.Sort(w)
		return a, w
	}
	if a, w := split("failure"); !slices.Equal(a, []string{"just-told", "plain"}) || !slices.Equal(w, []string{"rearmed"}) {
		t.Fatal("same result", a, w)
	}
	if a, w := split("success"); len(a) != 0 || !slices.Equal(w, []string{"just-told", "plain", "rearmed"}) {
		t.Fatal("different result", a, w)
	}
}

// Over HTTP, a worker's wait that times out is remembered; a status check with
// no wait and a read-only credential change nothing.
func TestCIWatchRemembersAnEndedWait(t *testing.T) {
	f := attemptProjectionFixture(t, true)
	options, _ := lifecycleOptions([]LifecycleSyncOptions{{Now: time.Now}})
	schedule := newLifecycleSchedule(options)
	schedule.readers = map[string]TargetReader{"test-capability": &ciWatchReader{pulls: map[int64]reviewprovider.Pull{}, states: map[int64]string{}}}
	attachLifecycleHints(t, f, schedule)
	admissionSQL(t, f, `INSERT INTO workers(project_id,id,name) VALUES(?,'waiter','Waiter')`, attemptProject)
	var head string
	var number int64
	if err := f.store.DB().QueryRow(`SELECT c.number,v.head_sha FROM review_current_pulls c JOIN review_pull_versions v ON v.project_id=c.project_id AND v.number=c.number WHERE v.state='open' LIMIT 1`).Scan(&number, &head); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, token, prefer string
		want                int
	}{{"no wait", f.admin, "wait=0", 0}, {"read-only", f.reader, "wait=1", 0}, {"timed out", f.admin, "wait=1", 1}} {
		r := httptest.NewRequest("POST", "/api/v1/projects/"+attemptProject+"/reviews/ci/watch", strings.NewReader(encoded(map[string]any{"targets": []map[string]any{{"pull_number": number, "head_sha": head}}})))
		r.Header.Set("Authorization", "Bearer "+tc.token)
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-FC-Worker", "waiter")
		r.Header.Set("Prefer", tc.prefer)
		w := httptest.NewRecorder()
		f.handler.ServeHTTP(w, r)
		if w.Code != 200 {
			t.Fatal(tc.name, w.Code, w.Body.String())
		}
		var got int
		if err := f.store.DB().QueryRow(`SELECT count(*) FROM review_ci_waits WHERE worker_id='waiter' AND head_sha=?`, head).Scan(&got); err != nil || got != tc.want {
			t.Errorf("%s: %d remembered waits, want %d: %v", tc.name, got, tc.want, err)
		}
	}
}

// The label needs proof on both sides: a new run failed after a pass, and the
// pass was recorded against the same base. Clients that don't ask never see it.
func TestCIWaitLabelsFailuresWithoutACodeChange(t *testing.T) {
	f := attemptProjectionFixture(t, true)
	head, base := strings.Repeat("a", 40), strings.Repeat("b", 40)
	admissionSQL(t, f, `INSERT INTO review_ci_results(project_id,pull_number,head_sha,result,base_sha,sent_at) VALUES(?,2,?,'success',?,'2026-12-22T04:00:00Z')`, attemptProject, head, base)
	check := []reviewprovider.RequiredCIAssessmentCheck{{Context: "validate", AppID: actionsAppID, State: "failed", CheckRunID: 5, RunID: 2}}
	rerun := headCIObservation("failed", check, headCIRun(1, 1, "completed", "success", 0), headCIRun(2, 1, "completed", "failure", 9))
	first := headCIObservation("failed", check, headCIRun(2, 1, "completed", "failure", 9))
	gate := headCIObservation("failed", append(slices.Clone(check), reviewprovider.RequiredCIAssessmentCheck{Context: reviewprovider.MergeGateContext, State: "failed", StatusID: 1}), rerun.Actions.Runs...)
	for _, tc := range []struct {
		name, header, base string
		o                  reviewprovider.CIObservation
		want               bool
	}{
		{"new run after a pass", "1", base, rerun, true},
		{"older client", "", base, rerun, false},
		{"base moved", "1", strings.Repeat("c", 40), rerun, false},
		{"first run failed", "1", base, first, false},
		{"review gate failed too", "1", base, gate, false},
	} {
		r := httptest.NewRequest("POST", "/", nil)
		if tc.header != "" {
			r.Header.Set(codeChangeHeader, tc.header)
		}
		items := []CIWatchItem{{CIWatchTarget: CIWatchTarget{PullNumber: 2}, State: "failed", ObservedHeadSHA: head, ObservedBaseSHA: tc.base, FailedWithoutCodeChange: requiredFailuresWithoutChange(tc.o)}}
		f.e.labelFailuresWithoutChange(r, evidenceReadScope(t, f, attemptProject, f.reader), items)
		if items[0].FailedWithoutCodeChange != tc.want {
			t.Errorf("%s: got %v", tc.name, items[0].FailedWithoutCodeChange)
		}
	}
}
