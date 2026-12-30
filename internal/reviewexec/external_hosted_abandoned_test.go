package reviewexec

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
	"github.com/FireController-FireDevOps/FireController/internal/reviews"
)

func TestExternalHostedAbandonedLateOriginalHeadPreservedOnce(t *testing.T) {
	t.Run("with undecided findings", func(t *testing.T) { testLateHostedResult(t, "abandoned", 1, false, false) })
	t.Run("clean after lane closes", func(t *testing.T) { testLateHostedResult(t, "abandoned", 0, false, false) })
	t.Run("late original returns before replacement", func(t *testing.T) { testLateHostedResult(t, "abandoned", 0, true, false) })
	t.Run("replacement returns before late original", func(t *testing.T) { testLateHostedResult(t, "abandoned", 0, true, true) })
	// A review CodeRabbit stopped after a push follows the same rules.
	t.Run("stopped after a push", func(t *testing.T) { testLateHostedResult(t, HostedSupersededReason, 1, false, false) })
	t.Run("stopped after a push, replacement first", func(t *testing.T) { testLateHostedResult(t, HostedSupersededReason, 0, true, true) })
	t.Run("stopped after a push, late original first", func(t *testing.T) { testLateHostedResult(t, HostedSupersededReason, 0, true, false) })
	t.Run("result for another comparison", func(t *testing.T) { testLateHostedResult(t, HostedComparisonChangedReason, 0, false, false) })
}

func testLateHostedResult(t *testing.T, ended string, findings int64, replace, replacementFirst bool) {
	f, a, _ := pendingHostedSettlementFixture(t, 2)
	if err := reviews.EnsureSchema(t.Context(), f.store); err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	f.e.Register(mux)
	reviews.Register(mux, f.store)
	f.handler = mux
	original := projectionPull(2)
	original.HeadSHA = a.Anchor.CandidateSHA
	publishMetadata := func(pull reviews.PullInput) {
		t.Helper()
		var revision int64
		if err := f.store.DB().QueryRow(`SELECT revision FROM review_workspace WHERE project_id=?`, attemptProject).Scan(&revision); err != nil && err != sql.ErrNoRows {
			t.Fatal(err)
		}
		response := f.request("POST", "/api/v1/projects/"+attemptProject+"/reviews/observations", f.admin, "metadata-"+pull.HeadSHA, encoded(reviews.ObservationRequest{ExpectedRevision: &revision, RepositoryID: a.Anchor.RepositoryID, Source: "synthetic-metadata", ObservedAt: stamp(), Queue: []reviews.PullInput{pull}}))
		if response.Code != 201 {
			t.Fatal(response.Code, response.Body.String())
		}
	}
	publishMetadata(original)
	now := stamp()
	signal := ActivityEvidence{AttemptID: a.ID, HeadSHA: original.HeadSHA, Kind: "hosted_check_observed", ObservedAt: now, TriggerID: "101", CheckRunID: 174, CheckStartedAt: now}
	if err := f.e.RecordActivityEvidence(t.Context(), attemptProject, a.ID, signal); err != nil {
		t.Fatal(err)
	}
	target := lifecycleTarget{project: attemptProject, repository: a.Anchor.RepositoryID, number: 2}
	at := time.Now().UTC()
	snapshot := externalSnapshot(1, a.Anchor.CandidateSHA)
	snapshot.ObservedAt = at.Add(2 * time.Second)
	snapshot.IssueComments = []reviewprovider.IssueComment{{ID: 101, Author: reviewprovider.Author{ID: 201, Login: "operator", Kind: "User"}, Body: a.Intent, CreatedAt: at, UpdatedAt: at}}
	snapshot.Reviews[0].SubmittedAt = at.Add(time.Second)
	if findings > 0 {
		snapshot.Reviews[0].Body = strings.Replace(snapshot.Reviews[0].Body, "posted: 0", "posted: 1", 1)
		line := int64(7)
		snapshot.ReviewComments = []reviewprovider.ReviewComment{{ID: 501, ReviewID: 401, Author: snapshot.Reviews[0].Author, HeadSHA: a.Anchor.CandidateSHA, OriginalHeadSHA: a.Anchor.CandidateSHA, Path: "original.go", Line: &line, OriginalLine: &line, Side: "RIGHT", CreatedAt: at.Add(time.Second), UpdatedAt: at.Add(time.Second), Body: "_⚠️ Potential issue_ | _🟠 Major_\n\n**Preserve a late genuine finding.**\n\nKeep this provider finding after local abandonment.\n\n<!-- cr-comment:v1:000000000000000000000001 -->"}}
	}
	runs, err := reviewprovider.DiscoverExternalHosted(snapshot, snapshot.Reviews[0].Author)
	if err != nil || len(runs) != 1 || !runs[0].Inventory.Complete || int64(len(runs[0].Inventory.Findings)) != findings || runs[0].NativeOperationID != a.OperationID || runs[0].TriggerCommentID != 101 {
		t.Fatal("supported original provider source not discovered", runs, err)
	}
	run := runs[0]
	warning := "Part of this review is unread. " + reviewprovider.HostedFindingsMissing
	if findings > 0 {
		for i := range 15 {
			run.Inventory.CoverageLimits = append(run.Inventory.CoverageLimits, fmt.Sprint("other ", i))
		}
		run.Inventory.CoverageLimits = append(run.Inventory.CoverageLimits, warning)
	}
	if count, held := reconciliationObserve(t, f, target, run, 100); count != 0 || held {
		t.Fatal("live native request was imported externally", count, held)
	}
	if ended == "abandoned" {
		body := hostedSettlementBody(a)
		body["external_action_stopped"] = false
		if response := hostedSettlementCall(t, f, a, "abandon-pending-late", body); response.Code != 200 {
			t.Fatal(response.Code, response.Body.String())
		}
	} else if _, err := f.e.SettleHostedMoved(t.Context(), a, ended, a.ExternalID, HostedMove{HeadSHA: strings.Repeat("c", 40), BaseRef: "main", State: "closed"}); err != nil {
		t.Fatal(err)
	}
	// Publishing prepared fixes changes current metadata while the provider can
	// still finish the abandoned original comparison. Neither may replace the other.
	moved := original
	moved.HeadSHA = strings.Repeat("c", 40)
	publishMetadata(moved)
	if ended == HostedComparisonChangedReason {
		// Its findings are kept, but it never completes the original request.
		if count, held := reconciliationObserve(t, f, target, run, 100); count != 1 || held {
			t.Fatal("result for another comparison was lost", count, held)
		}
		if rounds := roundRead(t, f, 2, "hosted"); rounds.Used != 0 {
			t.Fatalf("result for another comparison earned a round: %+v", rounds)
		}
		return
	}
	if findings == 0 && !replace {
		revision := int64(1)
		if _, err := f.e.ConfigureRoundControl(t.Context(), f.scope(t, attemptProject, f.admin, true), "close-with-late-result", 2, "hosted", RoundControlRequest{ExpectedRevision: &revision, Action: "close"}); err != nil {
			t.Fatal(err)
		}
	}
	readActivity := func() []ActivityEvidence {
		t.Helper()
		var result []ActivityEvidence
		err := f.e.readAdmission(t.Context(), func(ctx context.Context, tx *sql.Tx) error {
			var err error
			result, err = readAbandonedHostedActivity(ctx, tx, attemptProject, 2)
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		return result
	}
	if activity := readActivity(); ended == "abandoned" && (len(activity) != 1 || activity[0] != signal) {
		t.Fatalf("abandon or movement lost the old-head activity: %+v", activity)
	}
	var finishReplacement func() string
	if replace {
		f.e, err = New(f.store, attemptCapabilities, WithNativeProjection())
		if err != nil {
			t.Fatal(err)
		}
		finishReplacement = issueHostedReplacement(t, f, moved.HeadSHA)
		if replacementFirst {
			finishReplacement()
		}
	}
	before := transferAuthorityRows(t, f, true)
	if count, held := reconciliationObserve(t, f, target, run, 100); count != 1 || held {
		t.Fatal("late original result lost after head movement", count, held)
	}
	if count, held := reconciliationObserve(t, f, target, run, 100); count != 0 || held {
		t.Fatal("late result replay duplicated", count, held)
	}
	f.e, err = New(f.store, attemptCapabilities, WithNativeProjection())
	if err != nil {
		t.Fatal(err)
	}
	if count, held := reconciliationObserve(t, f, target, run, 100); count != 0 || held {
		t.Fatal("restart duplicated late source", count, held)
	}
	after := transferAuthorityRows(t, f, true)
	for _, table := range []string{"review_operations", "review_execution_attempts", "review_execution_evidence", "review_hosted_observations", "review_round_completions", "review_round_changes"} {
		if !reflect.DeepEqual(before[table], after[table]) {
			t.Fatal("late archive changed native authority/accounting", table)
		}
	}
	if replace && !replacementFirst {
		finishReplacement()
	}
	dry := int64(0)
	if findings == 0 {
		dry = 1
	}
	if after := roundRead(t, f, 2, "hosted"); after.Used != 1 || after.Dry != dry || after.Closed != (findings == 0 && !replace) {
		t.Fatalf("late result with unadjudicated findings counted incorrectly: %+v", after)
	}
	if activity := readActivity(); len(activity) != 0 {
		t.Fatalf("result did not replace the old activity: %+v", activity)
	}
	if err := ValidateRoundSnapshot(t.Context(), f.store.DB()); err != nil {
		t.Fatal(err)
	}
	var detail reviews.RunsResponse
	projectionRead(t, f, "/pulls/2/runs", &detail)
	var originalResult reviews.RunSummary
	for _, item := range detail.Items {
		if item.HeadSHA == a.Anchor.CandidateSHA {
			originalResult = item
		}
	}
	if originalResult.ID == "" || originalResult.Found != findings || originalResult.Accepted != 0 || originalResult.Finalized != (findings == 0) || !originalResult.Complete {
		t.Fatal("late source identity or findings changed", detail)
	}
	// The reader's warning stays on the run and its tile, and the merge waits
	// until an agent settles the run.
	var shown reviews.RunDetailResponse
	r := httptest.NewRequest("GET", "/api/v1/projects/"+attemptProject+"/reviews/runs/"+originalResult.ID, nil)
	r.Header.Set("Authorization", "Bearer "+f.reader)
	r.Header.Set("X-FC-Review-Start", "v1")
	w := httptest.NewRecorder()
	f.handler.ServeHTTP(w, r)
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &shown) != nil {
		t.Fatal(w.Code, w.Body.String())
	}
	originalResult = shown.Run
	if warned := slices.Contains(originalResult.CoverageLimits, warning); warned != (findings > 0) || originalResult.MissingFindings != warned || len(originalResult.CoverageLimits) > 16 {
		t.Fatal("reader warning lost", originalResult.MissingFindings, originalResult.CoverageLimits)
	}
	if err := f.e.readAdmission(t.Context(), func(ctx context.Context, tx *sql.Tx) error {
		state, err := channelProgress(ctx, tx, attemptProject, a.Anchor.RepositoryID, 2, "hosted")
		if state.ExternalPending != (findings > 0) || findings > 0 && !state.Pending {
			t.Fatal("unsettled external result does not hold the merge", state)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if current := lifecycleRead(t, f); current.HeadSHA != moved.HeadSHA {
		t.Fatal("historical result replaced current PR head", current.HeadSHA)
	}
	// Other cancellation reasons must not acquire the narrow abandonment exception.
	admissionSQL(t, f, `UPDATE review_operations SET reason='operator_verified_external_stop' WHERE id=?`, a.OperationID)
	err = f.e.readAdmission(t.Context(), func(ctx context.Context, tx *sql.Tx) error {
		owned, held, _, err := externalHostedNativeBinding(ctx, tx, target, run)
		if owned || !held {
			t.Fatal("unrelated cancellation used abandon exception", owned, held)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

func startHostedReplacement(t *testing.T, f *attemptFixture, head string) Attempt {
	t.Helper()
	body, err := f.e.Enqueue(t.Context(), f.scope(t, attemptProject, f.writer, false), "late-review-replacement", Request{
		ExpectedConfigurationRevision: 1, PullNumber: 2, Channel: "hosted", HeadSHA: head,
	})
	if err != nil {
		t.Fatal(err)
	}
	var receipt Receipt
	if err = json.Unmarshal(body, &receipt); err != nil {
		t.Fatal(err)
	}
	a := f.start(t, attemptProject, receipt)
	anchor := attemptAnchor(attemptProject, 2)
	anchor.CandidateSHA, anchor.ParentSHA = head, anchor.BaseSHA
	intent, err := reviewprovider.HostedTriggerBody(reviewprovider.HostedTriggerIntent{OperationID: a.OperationID, AttemptID: a.ID, HeadSHA: head})
	if err != nil {
		t.Fatal(err)
	}
	a, err = f.e.Admit(t.Context(), attemptProject, a.ID, a.Revision, anchor, intent)
	if err != nil {
		t.Fatal(err)
	}
	a, err = f.e.Advance(t.Context(), attemptProject, a.ID, a.Revision, "active", "posted", "201")
	if err != nil {
		t.Fatal(err)
	}
	return a
}

func issueHostedReplacement(t *testing.T, f *attemptFixture, head string, sourceTimes ...time.Time) func() string {
	t.Helper()
	a := startHostedReplacement(t, f, head)
	anchor := *a.Anchor
	return func() string {
		t.Helper()
		h, _, parsed := hostedEvidenceMetadataFixture()
		h.ObservedBaseSHA, h.TriggerCommentID = anchor.ParentSHA, 201
		h.Sources = []HostedFindingSource{}
		parsed.Findings, parsed.ReportedFindings = []reviewprovider.ParsedFinding{}, 0
		started, finished := stamp(), stamp()
		if len(sourceTimes) == 2 {
			started = sourceTimes[0].Format(time.RFC3339Nano)
			finished = sourceTimes[1].Format(time.RFC3339Nano)
		}
		digest := strings.Repeat("4", 64)
		in := ReviewEvidenceInput{
			CaptureID: "review_capture_" + digest[:32], CaptureSHA256: digest, CaptureBytes: 3072,
			StartedAt: started, FinishedAt: finished, ExpectedAnchor: anchor, Review: parsed, Hosted: h,
		}
		evidence, err := f.e.RecordReviewEvidence(t.Context(), attemptProject, a.ID, in)
		if err != nil {
			t.Fatal(err)
		}
		adjudicationComplete(t, f, a)
		return evidence.ID
	}
}

func TestBothHostedRequestsReturnLate(t *testing.T) {
	for _, replacementFirst := range []bool{false, true} {
		t.Run(fmt.Sprintf("replacementFirst=%t", replacementFirst), func(t *testing.T) {
			f, a, _ := pendingHostedSettlementFixture(t, 2)
			if err := reviews.EnsureSchema(t.Context(), f.store); err != nil {
				t.Fatal(err)
			}
			registerNewerReviewProjection(f)
			pull := projectionPull(2)
			pull.HeadSHA = a.Anchor.CandidateSHA
			response := f.request("POST", "/api/v1/projects/"+attemptProject+"/reviews/observations", f.admin, "two-late", encoded(reviews.ObservationRequest{ExpectedRevision: adjudicationRevision(0), RepositoryID: a.Anchor.RepositoryID, Source: "synthetic-metadata", ObservedAt: stamp(), Queue: []reviews.PullInput{pull}}))
			if response.Code != 201 {
				t.Fatal(response.Code, response.Body.String())
			}
			body := hostedSettlementBody(a)
			body["external_action_stopped"] = false
			if r := hostedSettlementCall(t, f, a, "abandon-first", body); r.Code != 200 {
				t.Fatal(r.Code, r.Body.String())
			}
			b := startHostedReplacement(t, f, pull.HeadSHA)
			if _, err := f.e.SettleHostedMoved(t.Context(), b, HostedSupersededReason, b.ExternalID, HostedMove{HeadSHA: strings.Repeat("c", 40), BaseRef: "main", State: "closed"}); err != nil {
				t.Fatal(err)
			}
			target := lifecycleTarget{project: attemptProject, repository: a.Anchor.RepositoryID, number: 2}
			observe := func(a Attempt, trigger int64, index int) {
				t.Helper()
				at := time.Now().UTC()
				s := externalSnapshot(2, pull.HeadSHA)
				s.ObservedAt = at.Add(2 * time.Second)
				s.IssueComments = []reviewprovider.IssueComment{{ID: trigger, Author: reviewprovider.Author{ID: 201, Login: "operator", Kind: "User"}, Body: a.Intent, CreatedAt: at, UpdatedAt: at}}
				s.Reviews = s.Reviews[index : index+1]
				s.Reviews[0].SubmittedAt = at.Add(time.Second)
				runs, err := reviewprovider.DiscoverExternalHosted(s, s.Reviews[0].Author)
				if err != nil || len(runs) != 1 || runs[0].NativeOperationID != a.OperationID {
					t.Fatal(runs, err)
				}
				if count, held := reconciliationObserve(t, f, target, runs[0], 100); count != 1 || held {
					t.Fatal(count, held)
				}
			}
			if replacementFirst {
				observe(b, 201, 1)
			}
			observe(a, 101, 0)
			if !replacementFirst {
				observe(b, 201, 1)
			}
			if got := externalArchiveCount(t, f); got != 2 {
				t.Fatal("archived", got)
			}
			if got := roundRead(t, f, 2, "hosted"); got.Used != 1 || got.Dry != 1 {
				t.Fatalf("two late results spent the same round twice: %+v", got)
			}
			if err := ValidateRoundSnapshot(t.Context(), f.store.DB()); err != nil {
				t.Fatal(err)
			}
		})
	}
}
