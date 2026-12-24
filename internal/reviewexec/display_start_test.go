package reviewexec

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/reviews"
)

func TestHostedDisplayStartSurvivesCompletion(t *testing.T) {
	f, attempt, input := hostedPublicationFixture(t, false)
	ctx := t.Context()
	now := time.Now().UTC()
	signal := ActivityEvidence{
		AttemptID: attempt.ID, HeadSHA: attempt.Anchor.CandidateSHA,
		Kind: "hosted_processing_observed", ObservedAt: now.Format(time.RFC3339Nano),
		CommentUpdatedAt: now.Add(-time.Second).Format(time.RFC3339Nano),
		SourceCommentID:  21, ProviderRunID: input.Hosted.ProviderAttemptID, TriggerID: attempt.ExternalID,
	}
	if err := f.e.RecordActivityEvidence(ctx, attemptProject, attempt.ID, signal); err != nil {
		t.Fatal(err)
	}
	input.FinishedAt = time.Now().UTC().Format(time.RFC3339Nano)
	receipt, err := f.e.RecordReviewEvidence(ctx, attemptProject, attempt.ID, input)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.e.PublishEvidence(ctx, attemptProject, receipt.ID, cliPublicationPull(2)); err != nil {
		t.Fatal(err)
	}
	adjudicationComplete(t, f, attempt)
	raw := cliPublicationDetail(t, f, 2, receipt.ID)
	if raw.Run.DisplayStartAt != "" || raw.Run.StartedAt != input.StartedAt || raw.Run.FinishedAt != input.FinishedAt {
		t.Fatal("ordinary response changed the recorded source times", raw.Run)
	}
	read := func(route string, dst any, header ...string) {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, "/api/v1/projects/"+attemptProject+"/reviews"+route, nil)
		req.Header.Set("Authorization", "Bearer "+f.reader)
		req.Header.Set("X-FC-Review-Start", "v1")
		if len(header) == 2 {
			req.Header.Set(header[0], header[1])
		}
		w := httptest.NewRecorder()
		f.handler.ServeHTTP(w, req)
		if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), dst) != nil {
			t.Fatalf("read %s: %d %s", route, w.Code, w.Body.String())
		}
	}
	check := func(items []reviews.RunSummary) {
		t.Helper()
		for _, run := range items {
			if run.SourceRunID == receipt.ID {
				if run.DisplayStartAt != signal.ObservedAt || run.StartedAt != input.StartedAt || run.FinishedAt != input.FinishedAt {
					t.Fatal("display did not preserve the original activity and capture times", run)
				}
				return
			}
		}
		t.Fatal("missing published review")
	}
	for _, route := range []string{"/pulls/2/runs", "/pulls/2/runs?view=timeline"} {
		var response reviews.RunsResponse
		read(route, &response)
		check(response.Items)
	}
	for _, route := range []string{"/queue", "/queue?view=recent"} {
		var response reviews.QueueResponse
		read(route, &response)
		if len(response.Items) != 1 {
			t.Fatal("missing published PR", route, response.Items)
		}
		check(response.Items[0].RecentRuns)
	}
	var detail reviews.RunDetailResponse
	read("/runs/"+raw.Run.ID, &detail)
	check([]reviews.RunSummary{detail.Run})
	if detail.StartedAheadOf != nil {
		t.Fatal("a review that took its turn says it jumped ahead", detail.StartedAheadOf)
	}
	admissionSQL(t, f, `UPDATE review_execution_attempts SET started_ahead_json='[4,7]' WHERE id=?`, attempt.ID)
	read("/runs/"+raw.Run.ID, &detail)
	if !slices.Equal(detail.StartedAheadOf, []int64{4, 7}) {
		t.Fatal("the review does not name the PRs it started before", detail.StartedAheadOf)
	}
	var pull reviews.PullResponse
	read("/pulls/2", &pull)
	check(pull.Pull.RecentRuns)
	// The website's list and an agent's opted-in list show the lines this
	// round's exact comparison changed; an older client's list does not.
	admissionSQL(t, f, `UPDATE review_pull_versions SET head_sha=?,base_sha=?,metadata_json='{"diff":{"files":3,"additions":1200,"deletions":340}}' WHERE project_id=? AND number=2`, attempt.Anchor.CandidateSHA, attempt.Anchor.BaseSHA, attemptProject)
	for _, tc := range []struct {
		route, optIn string
		shown        bool
	}{{"/pulls/2/runs?view=timeline", "", true}, {"/pulls/2/runs", "1", true}, {"/pulls/2/runs", "", false}} {
		var response reviews.RunsResponse
		read(tc.route, &response, "X-FC-Run-Lines", tc.optIn)
		if len(response.Items) != 1 || (response.Items[0].Lines != nil) != tc.shown || tc.shown && *response.Items[0].Lines != (reviews.RunLines{Additions: 1200, Deletions: 340}) {
			t.Fatal("wrong round line change", tc, response.Items)
		}
	}
	// Another head cannot inherit the activity even if a retained diagnostic is corrupt.
	admissionSQL(t, f, `UPDATE review_activity_evidence SET body_json=json_set(body_json,'$.head_sha',?) WHERE attempt_id=?`, strings.Repeat("f", 40), attempt.ID)
	detail = reviews.RunDetailResponse{}
	read("/runs/"+raw.Run.ID, &detail)
	if detail.Run.DisplayStartAt != "" {
		t.Fatal("mismatched activity was displayed", detail.Run)
	}
}
