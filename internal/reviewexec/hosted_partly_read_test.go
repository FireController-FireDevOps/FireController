package reviewexec

import (
	"context"
	"database/sql"
	"encoding/json"
	"net/http/httptest"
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
		name, limit  string
		missing, raw bool
	}{
		{"missing", "CodeRabbit's review lists 2 more findings than FireController could read. " + reviewprovider.HostedFindingsMissing, true, false},
		// Raw text waits for a decision like any finding, and holds nothing else.
		{"raw text", reviewprovider.HostedLayoutUnrecognised + "FireController imported the raw text of 1 finding in this CodeRabbit review.", false, true},
		{"unavailable files", "CodeRabbit reported 1 file not fully reviewed because its changes were unavailable: a.go.", false, false},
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
			if strings.Contains(notice, "Layout not recognised") != tc.raw {
				t.Fatal("the notice does not explain the raw text", notice)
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
				missing := slices.Contains(reasons, HostedFindingsMissingReason)
				if !missing && !slices.Contains(reasons, "review_evidence_pending") {
					t.Fatal("undecided findings do not hold the merge", reasons)
				}
				return missing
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
			if _, err := f.e.ReadUnreadHosted(t.Context(), f.scope(t, attemptProject, f.admin, false), a.ID); (err == nil) != (tc.missing || tc.raw) {
				t.Fatal("raw comments", err)
			}
			alerted := func() (on bool) {
				t.Helper()
				if err := f.store.DB().QueryRow(`SELECT `+HostedLayoutUnknownSQL+` FROM review_operations o WHERE o.id=?`, a.OperationID).Scan(&on); err != nil {
					t.Fatal(err)
				}
				return on
			}
			if alerted() != tc.raw {
				t.Fatal("the operators' alert differs from the import")
			}
			release := func() error {
				return f.store.BackgroundWrite(t.Context(), func(ctx context.Context, tx *sql.Tx) error {
					_, err := releaseUnreadHostedTx(ctx, tx, core.Scope{ProjectID: attemptProject, PrincipalID: "principal_test"}, a.ID, hostedUnreadReleaseRequest{ExpectedRevision: a.Revision, OperationID: a.OperationID, Reason: "Recorded by hand."}, time.Now())
					return err
				})
			}
			err = release()
			if !tc.missing && !tc.raw {
				attemptCode(t, err, "hosted_unread_release_unavailable")
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if held() || marked() || alerted() {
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
