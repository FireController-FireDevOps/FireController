package reviewexec

import (
	"context"
	"database/sql"
	"sync/atomic"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
)

func provenLimit(at time.Time) error {
	return reviewprovider.RetainedGitHubRateLimit("limited", 60, reviewprovider.RetryTimingEvidence{State: "proven", ObservedAt: at.Add(-time.Minute), NotBefore: at})
}

// A lookahead read GitHub limited still proves its reset time when another
// PR decides the walk, and the latest proven time wins.
func TestRunSelectionWindowKeepsLatestProvenRetryTime(t *testing.T) {
	early := time.Now().Add(10 * time.Minute).UTC()
	late := early.Add(5 * time.Minute)
	reader := &refreshTestReader{pull: func(_ context.Context, _ string, n int64) (reviewprovider.Pull, error) {
		switch n {
		case 3:
			return reviewprovider.Pull{}, provenLimit(late)
		case 4:
			return reviewprovider.Pull{}, provenLimit(early)
		}
		return pipelinePull(n), nil
	}}
	reads := &runReads{reader: reader, pulls: map[string]map[int64]reviewprovider.Pull{}}
	results := reads.pullWindow(t.Context(), "owner/repo", 801, []int64{2, 3, 4})
	if len(results) != 1 || results[0].err != nil {
		t.Fatal("the live front PR must decide the window", results)
	}
	if !reads.retryNotBefore.Equal(late) {
		t.Fatal("discarded lookahead lost GitHub's reset time", reads.retryNotBefore)
	}
}

// The speculative next read beside a parent lookup also proves the time.
func TestRunSelectionParentLookaheadKeepsProvenRetryTime(t *testing.T) {
	reset := time.Now().Add(10 * time.Minute).UTC()
	done := make(chan struct{})
	reader := &parentPipelineReader{
		pull: func(context.Context, string, int64) (reviewprovider.Pull, error) {
			defer close(done)
			return reviewprovider.Pull{}, provenLimit(reset)
		},
		parent: func(context.Context, string, string) (reviewprovider.Pull, error) {
			<-done
			return pipelinePull(1), nil
		},
	}
	reads := pipelineReads(reader)
	if _, err := reads.ParentPull(t.Context(), "owner/repo", "branch-1"); err != nil {
		t.Fatal(err)
	}
	if !reads.retryNotBefore.Equal(reset) {
		t.Fatal("the speculative read's reset time was lost", reads.retryNotBefore)
	}
}

// A walk that restarts live because its choice moved keeps the reset time
// the first walk proved, and records it for the login.
func TestRunSelectionLiveRestartKeepsProvenRetryTime(t *testing.T) {
	queue := []int64{1, 2, 3, 4, 5}
	f := selectionFixtureWithQueue(t, queue)
	receipt, _ := selectionEnqueue(t, f, "retry-time-walk", "hosted", nil)
	r := selectionRead(t, f, receipt.ID)
	c, err := f.e.configurationRevision(t.Context(), r.ProjectID, r.ConfigurationRevision)
	if err != nil {
		t.Fatal(err)
	}
	pull := func(n int64) reviewprovider.Pull {
		p, _ := selectionSnapshotReader{}.Pull(t.Context(), "owner/repo", n)
		switch {
		case n == 1:
			p.State, p.Merged = "closed", true
		case n < 5:
			p.IsDraft = new(true)
		}
		return p
	}
	// #3 is not synced, so the first walk reads it as lookahead.
	for _, n := range []int64{1, 2, 4, 5} {
		f.e.syncedPulls.store(f.e.syncedPulls.generation(801, n), pull(n), time.Now())
	}
	reset := time.Now().Add(20 * time.Minute).UTC()
	var limitedOnce, verified atomic.Bool
	reader := &refreshTestReader{pull: func(_ context.Context, _ string, n int64) (reviewprovider.Pull, error) {
		p := pull(n)
		if n == 3 && limitedOnce.CompareAndSwap(false, true) {
			return reviewprovider.Pull{}, provenLimit(reset)
		}
		if n == 5 && verified.CompareAndSwap(false, true) {
			p.HeadSHA = "9999999999999999999999999999999999999999" // moved: walk again live
		}
		return p, nil
	}}
	choice, err := f.e.chooseRun(t.Context(), r, 801, c, reader)
	if err != nil || choice.state != "selected" || choice.number != 5 || !limitedOnce.Load() || !verified.Load() {
		t.Fatal(choice.state, choice.reason, choice.number, limitedOnce.Load(), verified.Load(), err)
	}
	if !choice.retryNotBefore.Equal(reset) {
		t.Fatal("the live restart lost the first walk's reset time", choice.retryNotBefore)
	}
	var stored time.Time
	if err := f.store.BackgroundRead(t.Context(), func(ctx context.Context, tx *sql.Tx) (err error) {
		stored, err = f.e.sourceLimitedUntil(ctx, tx, c.CapabilityID)
		return err
	}); err != nil || !stored.Equal(reset) {
		t.Fatal("the login's limit was not recorded", stored, err)
	}
}
