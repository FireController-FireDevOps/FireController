package reviewexec

import (
	"context"
	"database/sql"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
)

func TestAutomaticSelectionAfterClosedPull(t *testing.T) {
	for _, channel := range []string{"cli", "hosted"} {
		for _, ready := range []bool{false, true} {
			name := "held"
			if ready {
				name = "ready"
			}
			t.Run(channel+"/"+name, func(t *testing.T) {
				f := nextReviewFixture(t)
				policy := policyInput(1)
				policy.MaxReviewFiles = 2
				policyConfigure(t, f, f.scope(t, attemptProject, f.admin, true), "closed-front-policy", policy)
				reader := &refreshTestReader{pull: func(_ context.Context, _ string, n int64) (reviewprovider.Pull, error) {
					p := sourceRefreshStatusPull(n)
					if n == 2 {
						p.State = "closed"
					} else if !ready {
						p.ChangedFiles = 3
					}
					return p, nil
				}}
				enable, generate := schedulingLaneHelpers(channel)
				enable(t, f, 0, true)
				generate(t, f, true)
				selectionNext(t, f, reader)
				run := schedulingLatest(t, f)
				front := nextReviewChannel(t, nextReviewRead(t, f), channel)
				if front.PullNumber != 4 || front.QueuedPriority == nil || front.QueuedPriority.PullNumber != 4 {
					t.Errorf("next review shows the wrong PR: %+v", front)
				}
				if ready {
					if run.State != "selected" || cliWaitRead(t, f, run.OperationID).PullNumber != 4 || front.State != "ready" {
						t.Fatal(run, front)
					}
				} else if run.State != "held" || run.Reason != "project_file_limit" || front.Reason != run.Reason || run.OperationID != "" {
					t.Fatal("open PR's hold lost", run, front)
				}
				if got := attemptCount(t, f.store, `SELECT count(*) FROM review_operations WHERE pull_number=2`); got != 0 {
					t.Fatal("scheduled closed PR", got)
				}
			})
		}
	}
}

func TestClosedReviewWithPendingEvidenceDoesNotHideOpenHold(t *testing.T) {
	for _, channel := range []string{"cli", "hosted"} {
		t.Run(channel, func(t *testing.T) {
			var f *attemptFixture
			var a Attempt
			var plan SourcePlan
			if channel == "cli" {
				f, a, _, plan = coverageFixture(t, 1, false)
			} else {
				f, a, _, plan = hostedComparisonFixture(t, false)
			}
			adjudicationComplete(t, f, a)
			nextReviewClose(t, f, 2, channel, "close-with-pending")
			before := adjudicationState(t, f, a)
			later := laneDiagnosticPlan(4)
			later.SourceReason = "parent_moved"
			if err := f.e.readAdmission(t.Context(), func(ctx context.Context, tx *sql.Tx) error {
				for _, expected := range []int64{0, 2} {
					got, err := f.e.evaluateNextReview(ctx, tx, Run{ProjectID: attemptProject, Channel: channel, ExpectedPullNumber: expected}, 801, []SourcePlan{plan, later}, true)
					if err != nil {
						return err
					}
					if expected == 0 && (!got.holdsPull(4) || got.reason != "parent_moved") {
						t.Error("closed lane hid the actual hold", got)
					}
					if expected == 2 && (!got.holdsPull(2) || got.reason != "review_evidence_pending") {
						t.Error("missing original evidence hold", got)
					}
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			if adjudicationState(t, f, a) != before {
				t.Fatal("changed outstanding evidence")
			}
		})
	}
}
