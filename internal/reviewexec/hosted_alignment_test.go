package reviewexec

import (
	"context"
	"database/sql"
	"strings"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
	"github.com/FireController-FireDevOps/FireController/internal/reviews"
)

func postedHostedPull() reviews.PullInput {
	p := projectionPull(2)
	p.Complete, p.CIState, p.Mergeability = false, "", ""
	return p
}

func postedHostedFixture(t *testing.T) (*attemptFixture, Attempt, lifecycleTarget, reviewprovider.ExternalHostedRun, reviewprovider.ExternalHostedRun) {
	t.Helper()
	f, a, _ := pendingHostedSettlementFixture(t, 2)
	if err := reviews.EnsureSchema(t.Context(), f.store); err != nil {
		t.Fatal(err)
	}
	registerNewerReviewProjection(f)
	seed := reviews.ObservationRequest{ExpectedRevision: adjudicationRevision(0), RepositoryID: a.Anchor.RepositoryID, Source: "synthetic-metadata", ObservedAt: stamp(), Queue: []reviews.PullInput{projectionPull(2)}}
	if r := f.request("POST", "/api/v1/projects/"+attemptProject+"/reviews/observations", f.admin, "seed-original", encoded(seed)); r.Code != 201 {
		t.Fatal(r.Code, r.Body.String())
	}
	body := hostedSettlementBody(a)
	body["external_action_stopped"] = false
	if response := hostedSettlementCall(t, f, a, "abandon-before-alignment", body); response.Code != 200 {
		t.Fatal(response.Code, response.Body.String())
	}
	target := lifecycleTarget{project: attemptProject, repository: a.Anchor.RepositoryID, number: 2}
	at := time.Now().UTC()
	s := externalSnapshot(1, a.Anchor.CandidateSHA)
	s.ObservedAt = at.Add(2 * time.Second)
	s.IssueComments = []reviewprovider.IssueComment{{ID: 101, Author: reviewprovider.Author{ID: 201, Login: "operator", Kind: "User"}, Body: a.Intent, CreatedAt: at, UpdatedAt: at}}
	s.Reviews[0].SubmittedAt = at.Add(time.Second)
	s.Reviews[0].Body += "\nReviewing files that changed from the base of the PR and between " + a.Anchor.ParentSHA + " and " + a.Anchor.CandidateSHA + "."
	// The first collection includes an unrelated comment newer than its
	// observation clock. The provider result is readable, but attribution
	// waits for the next complete, consistently timed collection.
	later := at.Add(3 * time.Second)
	s.IssueComments = append(s.IssueComments, reviewprovider.IssueComment{ID: 102, Author: s.IssueComments[0].Author, Body: "Checking the build.", CreatedAt: later, UpdatedAt: later})
	archive, err := reviewprovider.DiscoverExternalHosted(s, s.Reviews[0].Author)
	if err != nil || len(archive) != 1 || !archive[0].Inventory.Complete || archive[0].NativeOperationID != "" {
		t.Fatal(archive, err)
	}
	s.ObservedAt = later
	runs, err := reviewprovider.DiscoverExternalHosted(s, s.Reviews[0].Author)
	if err != nil || len(runs) != 1 || !runs[0].Inventory.Complete || runs[0].NativeOperationID != a.OperationID {
		t.Fatal(runs, err)
	}
	return f, a, target, runs[0], archive[0]
}

func TestPostedHostedAcrossAlignment(t *testing.T) {
	for _, movement := range []string{"align", "retarget", "new-content"} {
		for _, order := range []string{"before", "after", "proof-after"} {
			t.Run(movement+"/"+order, func(t *testing.T) {
				f, a, target, run, prior := postedHostedFixture(t)
				observe := func(r reviewprovider.ExternalHostedRun, want int) {
					t.Helper()
					if n, held := reconciliationObserve(t, f, target, r, 100); held || n != want {
						t.Fatal(n, held)
					}
				}
				if order == "before" {
					observe(run, 1)
				}
				if order == "proof-after" {
					observe(prior, 1)
					if got := roundRead(t, f, 2, "hosted"); got.Used != 0 {
						t.Fatal("unproved credit", got)
					}
				}
				moved := postedHostedPull()
				switch movement {
				case "align":
					moved.HeadSHA, moved.BaseSHA = strings.Repeat("e", 40), strings.Repeat("f", 40)
				case "retarget":
					moved.BaseRef, moved.BaseSHA = "develop", strings.Repeat("f", 40)
				case "new-content":
					moved.HeadSHA = strings.Repeat("e", 40)
				}
				publishPRDebtPull(t, f, moved, "success")
				if order == "after" {
					observe(run, 1)
				}
				observe(run, 0)
				observe(run, 0)
				if got := roundRead(t, f, 2, "hosted"); got.Used != 1 || got.Dry != 1 {
					t.Fatal("missing or duplicate credit", got)
				}
				var result reviews.RunsResponse
				projectionRead(t, f, "/pulls/2/runs", &result)
				if len(result.Items) != 1 || result.Items[0].HeadSHA != a.Anchor.CandidateSHA || !result.Items[0].Finalized || result.Items[0].SourceRunID != run.SourceID || !strings.Contains(result.Items[0].Scope, a.Anchor.ParentSHA) {
					t.Fatal("lost original", result)
				}
				var owner string
				if err := f.store.DB().QueryRow("SELECT batch_id FROM review_round_external_members WHERE run_id=?", result.Items[0].ID).Scan(&owner); err != nil || owner != a.OperationID {
					t.Fatal("wrong operation", owner, err)
				}
				if err := ValidateRoundSnapshot(t.Context(), f.store.DB()); err != nil {
					t.Fatal(err)
				}
			})
		}
	}
}

func TestPostedHostedRequiresOriginalProof(t *testing.T) {
	for _, test := range []string{"wrong-base", "wrong-attempt", "another-trigger", "formerly-different-base", "changed-time", "changed-findings", "missing", "settled", "already-counted"} {
		t.Run(test, func(t *testing.T) {
			f, _, target, run, prior := postedHostedFixture(t)
			var want int64
			switch test {
			case "wrong-base":
				run.ReviewedBaseSHA = strings.Repeat("e", 40)
			case "wrong-attempt":
				run.NativeAttemptID = "review_attempt_" + strings.Repeat("e", 32)
			case "another-trigger":
				run.TriggerCommentID++
			case "formerly-different-base":
				prior.ReviewedBaseSHA = strings.Repeat("e", 40)
			case "changed-time":
				run.FinishedAt = run.FinishedAt.Add(time.Minute)
			case "changed-findings":
				prior.Inventory.Findings = []reviewprovider.HostedFinding{{SourceKey: "source-key", Title: "Initial", Detail: "Retain this finding", Severity: "low"}}
			case "missing":
				prior.Inventory.CoverageLimits = []string{reviewprovider.HostedFindingsMissing}
			}
			if n, held := reconciliationObserve(t, f, target, prior, 100); n != 1 || held {
				t.Fatal(n, held)
			}
			if test == "settled" || test == "already-counted" {
				count := test == "already-counted"
				if count {
					want = 1
				}
				id := reviews.ExternalHostedRunID(target.project, run.SourceID)
				request := ExternalHostedSettlement{CountRound: &count, Runs: []ExternalHostedSelectedRun{{RunID: id, Findings: []ExternalHostedDecision{}}}}
				if _, err := f.e.SettleExternalHosted(t.Context(), f.scope(t, attemptProject, f.admin, true), "manual-settlement", 2, request); err != nil {
					t.Fatal(err)
				}
			}
			if n, held := reconciliationObserve(t, f, target, run, 100); n != 0 || held {
				t.Fatal(n, held)
			}
			if got := roundRead(t, f, 2, "hosted"); got.Used != want {
				t.Fatalf("unexpected credit: %+v", got)
			}
			var history reviews.RunsResponse
			projectionRead(t, f, "/pulls/2/runs", &history)
			if len(history.Items) != 1 || history.Items[0].Found != int64(len(prior.Inventory.Findings)) || history.Items[0].Finalized != (test == "settled" || test == "already-counted") {
				t.Fatal("changed prior capture", history.Items)
			}
		})
	}
}

func TestPostedHostedRetainsUndecidedFinding(t *testing.T) {
	f, _, target, run, prior := postedHostedFixture(t)
	run.Inventory.Findings = []reviewprovider.HostedFinding{{SourceKey: "source-key", Title: "Initial", Detail: "Retain this finding", Severity: "low"}}
	prior.Inventory.Findings = run.Inventory.Findings
	if n, held := reconciliationObserve(t, f, target, prior, 100); n != 1 || held {
		t.Fatal(n, held)
	}
	changed := run
	changed.Inventory.Findings = []reviewprovider.HostedFinding{{SourceKey: "source-key", Title: "Initial", Detail: "Someone edited this finding", Severity: "low"}}
	reconciliationObserve(t, f, target, changed, 100)
	if got := roundRead(t, f, 2, "hosted"); got.Used != 0 {
		t.Fatal("changed evidence linked", got)
	}
	for range 2 {
		if n, held := reconciliationObserve(t, f, target, run, 100); n != 0 || held {
			t.Fatal(n, held)
		}
	}
	if got := roundRead(t, f, 2, "hosted"); got.Used != 1 || got.Dry != 0 {
		t.Fatal(got)
	}
	id := reviews.ExternalHostedRunID(target.project, run.SourceID)
	var detail reviews.RunDetailResponse
	projectionRead(t, f, "/runs/"+id, &detail)
	if detail.Run.Finalized || len(detail.Findings) != 1 || detail.Findings[0].Disposition != "unadjudicated" || detail.Findings[0].Detail != run.Inventory.Findings[0].Detail {
		t.Fatal(detail)
	}
	pending, err := reviews.PendingExternalHosted(t.Context(), f.store.DB(), target.project, target.repository, target.number, 1)
	if err != nil || len(pending) != 1 || pending[0] != id {
		t.Fatal("lost pending obligation", pending, err)
	}
	if err := ValidateRoundSnapshot(t.Context(), f.store.DB()); err != nil {
		t.Fatal(err)
	}
}

// The previous observer kept the run ID, commit and publication time, but
// no range. It cannot link itself without an independently proven reread.
func TestPostedHostedLegacyStandingSummary(t *testing.T) {
	f, a, target, r, _ := postedHostedFixture(t)
	r.ProviderRunID = "11111111-2222-4333-8444-555555555555"
	r.ReviewIDs = nil
	r.Inventory.Publication = reviewprovider.HostedPublication{Reason: "external_standing_zero_observed"}
	r.SourceID = "run:" + r.ProviderRunID
	at := r.FinishedAt.UTC().Format(time.RFC3339Nano)
	old := reviews.RunInput{SourceRunID: r.SourceID, Channel: "hosted", HeadSHA: r.HeadSHA, Reviewer: "CodeRabbit", Scope: "external hosted publication", Outcome: "completed", Attributable: true, Complete: true, StartedAt: at, FinishedAt: at, Findings: []reviews.Finding{}, CoverageLimits: []string{}}
	err := f.store.BackgroundWrite(t.Context(), func(ctx context.Context, tx *sql.Tx) error {
		if _, err := reviews.InitializeExternalHostedFrontier(ctx, tx, target.project, target.repository, target.number); err != nil {
			return err
		}
		_, err := publishExternalHostedInputs(ctx, tx, target, []reviews.RunInput{old})
		return err
	})
	if err != nil || externalArchiveCount(t, f) != 1 {
		t.Fatal(err)
	}
	moved := postedHostedPull()
	moved.HeadSHA = strings.Repeat("f", 40)
	publishPRDebtPull(t, f, moved, "success")
	unknown := r
	unknown.ReviewedBaseSHA = ""
	reconciliationObserve(t, f, target, unknown, 100)
	if got := roundRead(t, f, 2, "hosted"); got.Used != 0 {
		t.Fatal("linked without range", got)
	}
	before := reconciliationCurrent(t, f)
	digest := projectionDigest(t, f, before.SnapshotID)
	r.ReviewedBaseSHA = a.Anchor.MergeBaseSHA
	for range 2 {
		if n, held := reconciliationObserve(t, f, target, r, 100); n != 0 || held {
			t.Fatal(n, held)
		}
	}
	if got := roundRead(t, f, 2, "hosted"); got.Used != 1 || got.Dry != 1 {
		t.Fatal("missing original credit", got)
	}
	if projectionDigest(t, f, before.SnapshotID) != digest || externalArchiveCount(t, f) != 1 || reconciliationCurrent(t, f).Pull.HeadSHA != moved.HeadSHA {
		t.Fatal("changed the original history or current head")
	}
	if err := ValidateRoundSnapshot(t.Context(), f.store.DB()); err != nil {
		t.Fatal(err)
	}
}
