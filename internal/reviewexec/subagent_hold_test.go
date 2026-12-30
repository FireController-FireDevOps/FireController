package reviewexec

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/reviews"
)

func TestSubagentOpenFindingsHoldMergeAndRemind(t *testing.T) {
	f, a, ev, plan := coverageFixture(t, 0, false)
	assessmentPolicy(t, f, 1, []string{"cli"})
	coverageFinalize(t, f, a, ev, 0)
	n := plan.Pull.Number
	if err := reviews.EnsureSchema(t.Context(), f.store); err != nil {
		t.Fatal(err)
	}
	if err := f.store.BackgroundWrite(t.Context(), func(ctx context.Context, tx *sql.Tx) error {
		_, err := reviews.PublishExecutionQueue(ctx, tx, core.Scope{ProjectID: attemptProject, PrincipalID: "service-lifecycle-sync"}, nil, []int64{2, 4}, 0)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	publishPRDebtStatus(t, f, n, plan.Pull.HeadSHA, "Test", "success", false)
	project, err := f.e.MergeGateProject(t.Context(), attemptProject)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	reviews.Register(mux, f.store, reviews.Readers{WakeMergeGate: f.e.WakeMergeGate})
	f.handler = mux
	path := "/api/v1/projects/" + attemptProject + "/reviews/subagent-reports"
	post := func(suffix, key string, in any) reviews.SubagentReceipt {
		select {
		case <-f.e.MergeGateWake():
		default:
		}
		w := f.request("POST", path+suffix, f.writer, key, encoded(in))
		var out reviews.SubagentReceipt
		if w.Code/100 != 2 || json.Unmarshal(w.Body.Bytes(), &out) != nil {
			t.Fatal(w.Code, w.Body.String())
		}
		select {
		case <-f.e.MergeGateWake():
		default:
			t.Error("gate not notified")
		}
		return out
	}
	scope := f.scope(t, attemptProject, f.writer, false)
	check := func(undecided, fixes int) {
		t.Helper()
		reasons, err := f.e.MergeGateReviewReasons(t.Context(), project, n)
		if err != nil || len(reasons) > 1 || (len(reasons) == 1 && reasons[0] != "review_evidence_pending") || (len(reasons) > 0) != (undecided+fixes > 0) {
			t.Errorf("gate %v %v", reasons, err)
		}
		progress, err := f.e.readRoundProgress(t.Context(), scope, []int64{n}, roundProgressView{subagents: true, incomingRoutes: true})
		if err != nil || len(progress.Items) != 1 || progress.Items[0].SubagentPending != int64(undecided+fixes) {
			t.Fatalf("progress %+v %v", progress, err)
		}
		item := progress.Items[0]
		item.Channels = []RoundProgressChannel{{Channel: "cli", Configured: true, Closed: true}}
		if pullMergeReviewClosed(item, []string{"cli"}) != (undecided+fixes == 0) {
			t.Error("merge control disagrees")
		}
		d := readPRDebt(t, f, n)
		if d.Undecided != undecided || d.Unfixed != fixes || !d.FindingsComplete || d.UndecidedSince.IsZero() != (undecided == 0) || d.UnfixedSince.IsZero() != (fixes == 0) {
			t.Errorf("debt %+v", d)
		}
		x, y := f.e.readOwnFindingAttention(t.Context(), scope, []int64{n}, true)
		if x[n].count != int64(fixes) || y[n].count != int64(undecided) {
			t.Errorf("wait %v %v", x, y)
		}
	}
	check(0, 0)
	earliest := time.Now().Add(-time.Minute)
	r := post("", "sa-open", reviews.SubagentRecordRequest{PullNumber: n, HeadSHA: strings.Repeat("b", 40), Reviewer: "Independent", Scope: "test", FinishedAgoSeconds: 7200, Findings: []reviews.SubagentFindingInput{{Title: "One", Detail: "Check", Severity: "low"}, {Title: "Two", Detail: "Check", Severity: "low", Disposition: "accepted", Reason: "Confirmed"}}})
	check(1, 1)
	before := readPRDebt(t, f, n)
	if before.UndecidedSince.Before(earliest) || before.UnfixedSince.Before(earliest) {
		t.Fatalf("late filing backdated reminder clocks: %+v", before)
	}
	r = post("/"+r.ID+"/updates", "sa-retime", reviews.SubagentUpdateRequest{
		ExpectedRevision: &r.Revision,
		Retime:           &reviews.SubagentRetimeInput{FinishedAgoSeconds: 10800, DurationSeconds: 60, Reason: "Correct finish"},
	})
	after := readPRDebt(t, f, n)
	if !after.UndecidedSince.Equal(before.UndecidedSince) || !after.UnfixedSince.Equal(before.UnfixedSince) {
		t.Fatalf("retime changed reminder clocks: %+v -> %+v", before, after)
	}
	x, y := f.e.readOwnFindingAttention(t.Context(), scope, []int64{n}, true)
	if len(x[n].items) != 1 || len(y[n].items) != 1 || x[n].items[0] != (OwnFindingRef{r.ID, 1}) || y[n].items[0] != (OwnFindingRef{r.ID, 0}) {
		t.Error("wrong run handles")
	}
	post("/"+r.ID+"/updates", "sa-clear", map[string]any{"expected_revision": r.Revision, "decisions": []any{map[string]any{"finding": 0, "disposition": "rejected", "reason": "Already covered"}}, "fixes": []any{map[string]any{"finding": 1, "expected_sha": "", "fix_sha": strings.Repeat("d", 40), "proof_note": "Fixed"}}})
	check(0, 0)
}
