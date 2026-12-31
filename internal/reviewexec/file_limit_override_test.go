package reviewexec

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
)

func TestFileLimitOverrideHTTPStrictBooleanAndRetainedChoice(t *testing.T) {
	testBypassHTTPStrictBooleanAndRetainedChoice(t, "override_file_limit")
}

func fileOverrideEnqueue(t *testing.T, f *attemptFixture, key, channel string, allow bool) (Receipt, Request) {
	t.Helper()
	request := Request{ExpectedConfigurationRevision: 1, PullNumber: 2, Channel: channel, HeadSHA: strings.Repeat("a", 40), OverrideFileLimit: allow}
	body, err := f.e.Enqueue(t.Context(), f.scope(t, attemptProject, f.writer, false), key, request)
	if err != nil {
		t.Fatal(err)
	}
	var r Receipt
	if json.Unmarshal(body, &r) != nil {
		t.Fatal("receipt")
	}
	return r, request
}
func TestFileLimitOverrideOnlySkipsProjectCeiling(t *testing.T) {
	for _, channel := range []string{"cli", "hosted"} {
		for _, tc := range []struct {
			name         string
			changedFiles int64
			override     bool
			held         bool
		}{
			{name: "at_limit", changedFiles: 1},
			{name: "over_limit", changedFiles: 2, held: true},
			{name: "over_limit_with_override", changedFiles: 2, override: true},
		} {
			t.Run(channel+"/"+tc.name, func(t *testing.T) {
				f := newAttemptFixture(t)
				policy := policyInput(1)
				policy.MaxReviewFiles = 1
				policyConfigure(t, f, f.scope(t, attemptProject, f.admin, true), "ceiling", policy)
				f.configure(t, attemptProject, "test-capability", 0, false)
				roundGrant(t, f, 2, channel, 0, 1, 3, "open-rounds")
				receipt, _ := fileOverrideEnqueue(t, f, tc.name, channel, tc.override)
				a := f.start(t, attemptProject, receipt)
				anchor := attemptAnchor(attemptProject, 2)
				anchor.ParentSHA = anchor.BaseSHA
				if channel == "cli" {
					in := CLIAllowanceObservation{Anchor: anchor, ObservedAt: stamp(), Remaining: 1, Limit: 1, RollingWindowMS: 1, ChangedFiles: tc.changedFiles}
					err := f.e.RecordCLIAllowance(t.Context(), attemptProject, a.ID, 1, in)
					if tc.held {
						attemptCode(t, err, "review_held")
						return
					}
					if err != nil {
						t.Fatal(err)
					}
					in.ChangedFiles = 0
					attemptCode(t, f.e.RecordCLIAllowance(t.Context(), attemptProject, a.ID, 1, in), "validation_failed")
				} else {
					poster := reviewprovider.Author{ID: 12, Login: "poster", Kind: "User"}
					bot := reviewprovider.Author{ID: 30, Login: "synthetic-provider", Kind: "Bot"}
					q, _, err := f.e.BeginHostedAllowanceQuery(t.Context(), attemptProject, a.ID, 1, anchor, poster, bot)
					if err != nil {
						t.Fatal(err)
					}
					q, err = f.e.ConfirmHostedAllowanceQuery(t.Context(), attemptProject, a.ID, 1, hostedQueryComment(t, q))
					if err != nil {
						t.Fatal(err)
					}
					hash := strings.Repeat("c", 64)
					in := HostedAllowanceInput{QueryID: q.ID, Anchor: anchor, ObservedAt: stamp(), ChangedFiles: tc.changedFiles, CaptureID: "review_capture_" + hash[:32], CaptureSHA256: hash, CaptureBytes: 1, Observation: reviewprovider.HostedAllowanceObservation{State: "available_observed", Reason: "provider_available_observed", QueryCommentID: q.Comment.ID, ResponseCommentID: 92, QueryCreatedAt: q.Comment.CreatedAt, ResponseCreatedAt: q.Comment.CreatedAt.Add(time.Nanosecond)}}
					err = f.e.RecordHostedAllowance(t.Context(), attemptProject, a.ID, 1, in)
					if tc.held {
						attemptCode(t, err, "review_held")
						return
					}
					if err != nil {
						t.Fatal(err)
					}
					intent, err := reviewprovider.HostedTriggerBody(reviewprovider.HostedTriggerIntent{OperationID: a.OperationID, AttemptID: a.ID, HeadSHA: anchor.CandidateSHA})
					if err != nil {
						t.Fatal(err)
					}
					a, err = f.e.Admit(t.Context(), attemptProject, a.ID, 1, anchor, intent)
					if err != nil {
						t.Fatal(err)
					}
					plan := hostedActionSource(a)
					if err = f.e.VerifyHostedAction(t.Context(), attemptProject, a.ID, a.Revision, plan); err != nil {
						t.Fatal("final action lost override", err)
					}
					plan.Pull.HeadSHA = strings.Repeat("f", 40)
					attemptCode(t, f.e.VerifyHostedAction(t.Context(), attemptProject, a.ID, a.Revision, plan), "review_held")
				}
				control, err := f.e.ReadRoundControl(t.Context(), f.scope(t, attemptProject, f.admin, true), 2, channel)
				if err != nil {
					t.Fatal(err)
				}
				one := control.Revision
				_, err = f.e.ConfigureRoundControl(t.Context(), f.scope(t, attemptProject, f.admin, true), "closed", 2, channel, RoundControlRequest{ExpectedRevision: &one, Action: "close"})
				if err != nil {
					t.Fatal(err)
				}
				if channel == "cli" {
					_, err = f.e.ExecutionContext(t.Context(), attemptProject, a.OperationID)
				} else {
					err = f.e.VerifyHostedAction(t.Context(), attemptProject, a.ID, a.Revision, hostedActionSource(a))
				}
				attemptCode(t, err, "review_round_closed")
				p, err := f.e.ReadPolicy(t.Context(), f.scope(t, attemptProject, f.admin, true))
				if err != nil || p.Policy.MaxReviewFiles != 1 {
					t.Fatal("override changed policy", err)
				}
			})
		}
	}
}

func TestAutomaticReviewFileLimitHoldsBeforeAttempt(t *testing.T) {
	for _, channel := range []string{"cli", "hosted"} {
		for _, nextFits := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/next_fits_%t", channel, nextFits), func(t *testing.T) {
				f := nextReviewFixture(t)
				admin := f.scope(t, attemptProject, f.admin, true)
				queue := []int64{2}
				if nextFits {
					queue = append(queue, 4)
				}
				one := int64(1)
				_, err := f.e.Configure(t.Context(), admin, "file-limit-queue", Configuration{
					ExpectedRevision: &one, CapabilityID: "test-capability", Mode: "independent",
					Queue: queue, Channels: []string{"cli", "hosted"},
				})
				if err != nil {
					t.Fatal(err)
				}
				policy := policyInput(1)
				policy.MaxReviewFiles = 2
				policyConfigure(t, f, admin, "file-limit-policy", policy)

				pull := sourceRefreshStatusPull(2)
				pull.ChangedFiles = 3
				reader := &refreshTestReader{pull: func(_ context.Context, _ string, n int64) (reviewprovider.Pull, error) {
					if n == 2 {
						return pull, nil
					}
					next := sourceRefreshStatusPull(n)
					next.ChangedFiles = 2
					return next, nil
				}}
				enable, generate := schedulingLaneHelpers(channel)
				enable(t, f, 0, true)
				generate(t, f, true)
				selectionNext(t, f, reader)
				run := schedulingLatest(t, f)
				scope := selectionScope(t, f, attemptProject, f.writer, "read")
				diagnostic, err := f.e.ReadLaneDiagnosticSelection(t.Context(), scope, channel)
				if err != nil {
					t.Fatal(err)
				}
				if candidate := diagnostic.Candidates[0]; candidate.LocalState != "held" || candidate.LocalReason != "project_file_limit" || candidate.Selection != "" {
					t.Fatal("oversized candidate did not hold up front", candidate)
				}
				front := nextReviewChannel(t, nextReviewRead(t, f), channel)
				if holds := front.FileLimitHolds; len(holds) != 1 || holds[0].PullNumber != 2 || holds[0].HeadSHA != pull.HeadSHA {
					t.Fatal("browser is missing the exact held comparison", front)
				}
				if got := attemptCount(t, f.store, `SELECT count(*) FROM review_operations WHERE pull_number=2`); got != 0 {
					t.Fatal("oversized PR spent an operation", got)
				}
				if got := attemptCount(t, f.store, `SELECT count(*) FROM review_execution_attempts`); got != 0 {
					t.Fatal("source selection spent an attempt", got)
				}
				if nextFits {
					if front.State != "ready" || front.PullNumber != 4 {
						t.Fatal("oversized PR blocked the next ready PR", front)
					}
				} else {
					if run.State != "held" || run.Reason != "project_file_limit" || run.OperationID != "" || front.Reason != run.Reason {
						t.Fatal("oversized queue front did not hold", run, front)
					}
					generate(t, f, false)

					pull.HeadSHA, pull.ChangedFiles = strings.Repeat("c", 40), 1
					refresh := sourceRefreshStatusRun(t, f, SourceRefreshRequest{
						ExpectedConfigurationRevision: 2, PullNumber: 2, HeadSHA: pull.HeadSHA,
					}, reader)
					if refresh.State != "completed" {
						t.Fatal("push observation failed", refresh)
					}
					generate(t, f, true)
					selectionNext(t, f, reader)
					run = schedulingLatest(t, f)
					if front := nextReviewChannel(t, nextReviewRead(t, f), channel); front.State != "ready" || front.HeadSHA != pull.HeadSHA || len(front.FileLimitHolds) != 0 {
						t.Fatal("smaller comparison did not release the hold", front)
					}
				}
				if run.State != "selected" || run.OperationID == "" {
					t.Fatal("eligible PR did not select", run)
				}
				number, head := int64(2), pull.HeadSHA
				if nextFits {
					number, head = 4, strings.Repeat("a", 40)
				}
				if op := cliWaitRead(t, f, run.OperationID); op.PullNumber != number || op.HeadSHA != head || op.OverrideFileLimit {
					t.Fatal("unexpected automatic operation", op)
				}
				f.start(t, attemptProject, Receipt{ID: run.OperationID})
			})
		}
	}
}
