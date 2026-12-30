package reviewruntime

import (
	"context"
	"database/sql"
	"strings"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/reviewexec"
	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
	"github.com/FireController-FireDevOps/FireController/internal/reviews"
)

type abandonedCheckProvider struct {
	HostedProvider
	t          *testing.T
	repository string
	checks     map[string]reviewprovider.HostedActivity
	heads      []string
}

func (p *abandonedCheckProvider) ObserveHostedActivity(_ context.Context, repository, head string, selector reviewprovider.HostedActivitySelector) (reviewprovider.HostedActivity, error) {
	p.heads = append(p.heads, head)
	check, found := p.checks[head]
	if !found || repository != p.repository || selector.Mode != "check_run" || selector.AppID != 347564 ||
		selector.ProviderActorID != 136622811 || selector.TriggerAt.IsZero() || check.StartedAt.Before(selector.TriggerAt) ||
		!selector.StartedBefore.IsZero() && !check.StartedAt.Before(selector.StartedBefore) {
		p.t.Fatalf("wrong check source for the abandoned review: repository %q, head %q, selector %+v", repository, head, selector)
	}
	return check, nil
}

func TestAbandonedHostedCheckSettlesWithCommitStatusCapability(t *testing.T) {
	f, record := runtimeStandingFixture(t, nil, nil)
	ctx := t.Context()
	store, engine, attempt := f.f.store, f.f.engine, f.a
	if err := reviews.EnsureSchema(ctx, store); err != nil {
		t.Fatal(err)
	}
	recoveryRuntimeMetadata(t, f.f, attempt)

	comment := record.Snapshot.IssueComments[0]
	trigger := reviewprovider.HostedTriggerRecovery{State: "adopted", CommentID: comment.ID, CreatedAt: comment.CreatedAt}
	oldStart := comment.CreatedAt.Add(time.Second)
	newStart := oldStart.Add(time.Second)
	published := newStart.Add(time.Second)
	finished := published.Add(time.Second)
	stamp := func(at time.Time) string { return at.Format(time.RFC3339Nano) }
	if err := engine.RecordHostedSubmissionEvidence(ctx, attempt.ProjectID, attempt.ID, f.anchor, trigger, record.Snapshot.ObservedAt); err != nil {
		t.Fatal(err)
	}
	old := reviewexec.ActivityEvidence{AttemptID: attempt.ID, HeadSHA: f.anchor.CandidateSHA, Kind: "hosted_processing_observed",
		ObservedAt: stamp(record.Snapshot.ObservedAt), TriggerID: attempt.ExternalID, CommentUpdatedAt: stamp(oldStart),
		SourceCommentID: 501, ProviderRunID: runtimeStandingRun}
	if err := engine.RecordActivityEvidence(ctx, attempt.ProjectID, attempt.ID, old); err != nil {
		t.Fatal(err)
	}
	// Model the already settled local journal while leaving the original
	// provider check in progress and the retained processing signal checkless.
	attempt, err := engine.Advance(ctx, attempt.ProjectID, attempt.ID, attempt.Revision, "cancelled", "operator_abandoned_pending", attempt.ExternalID)
	if err != nil {
		t.Fatal(err)
	}
	newHead := strings.Repeat("5", 40)
	scope := f.f.scopeWithAccess(t, f.f.writer, false, "write")
	if err = store.BackgroundWrite(ctx, func(ctx context.Context, tx *sql.Tx) error {
		if _, err := reviews.InitializeExternalHostedFrontier(ctx, tx, attempt.ProjectID, f.anchor.RepositoryID, f.anchor.PullNumber); err != nil {
			return err
		}
		_, changed, err := reviews.PublishExternalHosted(ctx, tx, scope, f.anchor.RepositoryID, f.anchor.PullNumber, []reviews.RunInput{{
			SourceRunID: "run:17171717-1717-1717-1717-171717171717", Channel: "hosted", HeadSHA: newHead,
			Reviewer: "CodeRabbit", Scope: "external hosted publication", Outcome: "completed", Complete: true, Attributable: true,
			StartedAt: stamp(published), FinishedAt: stamp(published), Findings: []reviews.Finding{}, CoverageLimits: []string{},
		}})
		if err == nil && !changed {
			t.Fatal("newer review was not imported by the fixture")
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}

	p := &abandonedCheckProvider{t: t, repository: f.anchor.Repository, checks: map[string]reviewprovider.HostedActivity{
		f.anchor.CandidateSHA: {State: "active", CheckStatus: "in_progress", SourceID: 150976203550, ObservedAt: finished, StartedAt: oldStart},
		newHead:               {State: "idle", CheckStatus: "completed", SourceID: 150999706536, ObservedAt: finished, StartedAt: newStart, CompletedAt: finished, Conclusion: "success"},
	}}
	d := HostedDriver{engine: engine, provider: p, capability: OperatorCapability{ID: "runtime-capability",
		Hosted: &HostedSettings{ProviderActorID: 136622811, ProviderLogin: "coderabbitai[bot]", ProgressMode: "commit_status"}}}
	candidates, err := engine.PendingHostedRecoveries(ctx, d.capability.ID)
	if err != nil || len(candidates) != 1 || !candidates[0].Abandoned {
		t.Fatalf("expected the abandoned attempt to be scheduled: %+v, %v", candidates, err)
	}
	d.observeAbandonedHostedCheck(ctx, candidates[0])

	got, err := engine.ReadHostedAttemptActivity(ctx, attempt.ProjectID, attempt)
	if err != nil || got == nil || got.Kind != old.Kind || got.CheckRunID != 150976203550 ||
		got.EndedWithoutResultAt != stamp(finished) || got.CheckStopped || len(p.heads) != 2 ||
		p.heads[0] != f.anchor.CandidateSHA || p.heads[1] != newHead {
		t.Fatalf("abandoned review did not end on its original comparison: evidence=%+v checks=%v err=%v", got, p.heads, err)
	}
	if d.capability.Hosted.ProgressMode != "commit_status" || d.recoveryReader().selector.Mode != "check_run" {
		t.Fatal("settlement changed the configured activity surface")
	}
}
