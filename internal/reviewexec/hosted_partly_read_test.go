package reviewexec

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
	"github.com/FireController-FireDevOps/FireController/internal/reviews"
)

// A Hosted review imported with findings possibly missing holds its PR's
// merge, says so in its notice and on its run, and an agent can read the raw
// comments and settle it. Ordinary coverage limits do none of that.
func TestHostedPartlyReadHoldsMergeUntilSettled(t *testing.T) {
	for _, tc := range []struct {
		name, limit string
		missing     bool
	}{
		{"missing", "CodeRabbit's review lists 2 more findings than FireController could read. " + reviewprovider.HostedFindingsMissing, true},
		{"unavailable files", "CodeRabbit reported 1 file not fully reviewed because its changes were unavailable: a.go.", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, a := completionNoticeStartedFixture(t, "hosted")
			a, evidence := completionNoticeCapture(t, f, a, true, tc.limit)
			// The PR's head has moved past the reviewed one: hold and release stay.
			moved := projectionPull(2)
			moved.HeadSHA = strings.Repeat("9", 40)
			if _, err := f.e.PublishEvidence(t.Context(), a.ProjectID, evidence.ID, &moved); err != nil {
				t.Fatal(err)
			}
			var head string
			if err := f.store.DB().QueryRow(`SELECT v.head_sha FROM review_current_pulls c JOIN review_pull_memberships m ON m.project_id=c.project_id AND m.number=c.number AND m.start_revision=c.start_revision JOIN review_pull_versions v ON v.project_id=m.project_id AND v.number=m.number AND v.version_revision=m.version_revision WHERE c.project_id=? AND c.number=2`, attemptProject).Scan(&head); err != nil || head != moved.HeadSHA {
				t.Fatal("the head did not move", head, err)
			}
			a, err := f.e.Advance(t.Context(), a.ProjectID, a.ID, a.Revision, "completed", "fixture_review_completed", "")
			if err != nil {
				t.Fatal(err)
			}
			assessmentPolicy(t, f, 1, []string{"hosted"})
			var notice string
			if err := f.store.DB().QueryRow(`SELECT body FROM inbox_messages`).Scan(&notice); err != nil || strings.Contains(notice, "review_hosted_unread_read") != tc.missing {
				t.Fatal("completion notice", notice, err)
			}
			held := func() bool {
				t.Helper()
				project, err := f.e.MergeGateProject(t.Context(), attemptProject)
				if err != nil {
					t.Fatal(err)
				}
				reasons, err := f.e.MergeGateReviewReasons(t.Context(), project, 2, head)
				if err != nil {
					t.Fatal(err)
				}
				return slices.Contains(reasons, HostedFindingsMissingReason)
			}
			marked := func() bool {
				t.Helper()
				r := httptest.NewRequest("GET", "/api/v1/projects/"+attemptProject+"/reviews/pulls/2", nil)
				r.Header.Set("Authorization", "Bearer "+f.reader)
				r.Header.Set("X-FC-Review-Start", "v1") // As the browser asks for display facts.
				w := httptest.NewRecorder()
				f.handler.ServeHTTP(w, r)
				var detail struct {
					Pull reviews.PullSummary `json:"pull"`
				}
				if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &detail) != nil || len(detail.Pull.RecentRuns) != 1 {
					t.Fatal("pull read", w.Code, w.Body.String())
				}
				return detail.Pull.RecentRuns[0].MissingFindings
			}
			if held() != tc.missing || marked() != tc.missing {
				t.Fatal("hold or run mark differs from the warning", held(), marked())
			}
			f.e.hostedUnreadReader = func(context.Context, *Engine, string, string) ([]HostedUnreadComment, error) {
				return []HostedUnreadComment{}, nil
			}
			if _, err := f.e.ReadUnreadHosted(t.Context(), f.scope(t, attemptProject, f.admin, false), a.ID); (err == nil) != tc.missing {
				t.Fatal("raw comments", err)
			}
			release := func() error {
				return f.store.BackgroundWrite(t.Context(), func(ctx context.Context, tx *sql.Tx) error {
					_, err := releaseUnreadHostedTx(ctx, tx, core.Scope{ProjectID: attemptProject, PrincipalID: "principal_test"}, a.ID, hostedUnreadReleaseRequest{ExpectedRevision: a.Revision, OperationID: a.OperationID, Reason: "Recorded by hand."}, time.Now())
					return err
				})
			}
			err = release()
			if !tc.missing {
				attemptCode(t, err, "hosted_unread_release_unavailable")
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if held() || marked() {
				t.Fatal("the settled review still holds its PR", held(), marked())
			}
			attemptCode(t, release(), "hosted_unread_release_unavailable")
			var valid bool
			if err := f.store.DB().QueryRow(`SELECT ` + HostedUnreadReleaseValidSQL + ` FROM review_hosted_unread_releases r JOIN review_operations o ON o.id=r.operation_id`).Scan(&valid); err != nil || !valid {
				t.Fatal("a backup would refuse this release", err)
			}
		})
	}
}

// A review holding a finding the reader really imported as raw text, with no
// severity and no file, holds the merge until that finding is decided and an
// agent has compared the import with the review. Neither alone lets the PR through.
func TestRawFindingHoldsMergeUntilDecidedAndCompared(t *testing.T) {
	for _, comparedFirst := range []bool{true, false} {
		t.Run(fmt.Sprintf("compared first %t", comparedFirst), func(t *testing.T) { rawFindingHoldsMerge(t, comparedFirst) })
	}
}

func rawFindingHoldsMerge(t *testing.T, comparedFirst bool) {
	t.Helper()
	raw := realRawFinding(t)
	if raw.Kind != reviewprovider.HostedUnrecognisedKind || raw.Severity != "unknown" || raw.Path != "" {
		t.Fatalf("the recording gave no raw finding: %+v", raw)
	}
	f, a := completionNoticeStartedFixture(t, "hosted")
	const index = 1 // Between two findings that were read.
	a, evidence := completionNoticeCaptureOf(t, f, a, true, func(in *ReviewEvidenceInput) {
		in.Review.Findings[index] = reviewprovider.ParsedFinding{Title: raw.Title, Detail: raw.Detail, Severity: raw.Severity}
		review := in.Hosted.ReviewIDs[0]
		in.Hosted.Sources[index] = HostedFindingSource{SourceKey: fmt.Sprintf("hosted-review:%d:%s:%s", review, raw.Kind, raw.Fingerprint), Fingerprint: raw.Fingerprint, Kind: raw.Kind, ReviewID: review}
	}, reviewprovider.HostedLayoutUnrecognised+"FireController imported the raw text of 1 finding in this CodeRabbit review. "+reviewprovider.HostedFindingsMissing)
	pull := projectionPull(2)
	if _, err := f.e.PublishEvidence(t.Context(), a.ProjectID, evidence.ID, &pull); err != nil {
		t.Fatal(err)
	}
	a, err := f.e.Advance(t.Context(), a.ProjectID, a.ID, a.Revision, "completed", "fixture_review_completed", "")
	if err != nil {
		t.Fatal(err)
	}
	assessmentPolicy(t, f, 1, []string{"hosted"})
	held := func(want string) {
		t.Helper()
		project, err := f.e.MergeGateProject(t.Context(), attemptProject)
		if err != nil {
			t.Fatal(err)
		}
		reasons, err := f.e.MergeGateReviewReasons(t.Context(), project, 2, pull.HeadSHA)
		if err != nil {
			t.Fatal(err)
		}
		for _, reason := range []string{HostedFindingsMissingReason, "review_evidence_pending"} {
			if slices.Contains(reasons, reason) != (reason == want) {
				t.Fatalf("merge reasons %q, want %q", reasons, want)
			}
		}
	}
	compare := func() {
		t.Helper()
		if err := f.store.BackgroundWrite(t.Context(), func(ctx context.Context, tx *sql.Tx) error {
			_, err := releaseUnreadHostedTx(ctx, tx, core.Scope{ProjectID: attemptProject, PrincipalID: "principal_test"}, a.ID, hostedUnreadReleaseRequest{ExpectedRevision: a.Revision, OperationID: a.OperationID, Reason: "Compared with the review; nothing is missing."}, time.Now())
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	adjudicationDecide(t, f, evidence.ID, "first", 0, 0, "rejected")
	adjudicationDecide(t, f, evidence.ID, "last", 1, 2, "rejected")
	held(HostedFindingsMissingReason)
	if comparedFirst {
		compare()
		held("review_evidence_pending")
		adjudicationDecide(t, f, evidence.ID, "raw", 2, index, "rejected")
	} else {
		adjudicationDecide(t, f, evidence.ID, "raw", 2, index, "rejected")
		held(HostedFindingsMissingReason)
		compare()
	}
	held("")
}

// realRawFinding reads a recorded review whose one marked item lost its location.
func realRawFinding(t *testing.T) reviewprovider.HostedFinding {
	t.Helper()
	body, err := os.ReadFile("../reviewprovider/testdata/coderabbit-hosted-compact-additional.json")
	if err != nil {
		t.Fatal(err)
	}
	var c struct {
		Intent          reviewprovider.HostedTriggerIntent       `json:"intent"`
		PostingActor    reviewprovider.Author                    `json:"posting_actor"`
		ProviderActor   reviewprovider.Author                    `json:"provider_actor"`
		EarliestPosting time.Time                                `json:"earliest_posting"`
		Snapshot        reviewprovider.HostedPublicationSnapshot `json:"snapshot"`
	}
	if err := json.Unmarshal(body, &c); err != nil {
		t.Fatal(err)
	}
	const location = "<div><code>design/project-management/implementation-tracking/world-runtime-and-movement.md</code>, lines <code>262</code> · <strong>Functional Correctness</strong> · <strong>Minor</strong> · <strong>Low value</strong></div>"
	for i := range c.Snapshot.Reviews {
		c.Snapshot.Reviews[i].Body = strings.Replace(c.Snapshot.Reviews[i].Body, location, "<div>In the tracker.</div>", 1)
	}
	got, err := reviewprovider.ExtractHostedFindingsLenient(c.Snapshot, c.Intent, c.PostingActor, c.ProviderActor, c.EarliestPosting)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range got.Findings {
		if f.Kind == reviewprovider.HostedUnrecognisedKind {
			return f
		}
	}
	return reviewprovider.HostedFinding{}
}
