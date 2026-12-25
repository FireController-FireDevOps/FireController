package instancehealth

import (
	"context"
	"errors"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
)

// branchCooldownDefault is GitHub's advice for a rate limit without a time to wait for.
const branchCooldownDefault = time.Minute

// cooledBranchReader asks GitHub nothing more through a reader that was rate
// limited until the time GitHub gave. Its reads fail meanwhile, so every
// branch keeps its last verdict. Nothing sleeps, and the deadline is kept only
// in this process, per reader: another login's branches are still read.
type cooledBranchReader struct {
	reader BranchCIReader
	m      *Monitor
}

func (m *Monitor) branchCIReader(ctx context.Context, project string) BranchCIReader {
	reader := m.config.BranchCI(ctx, project)
	if reader == nil {
		return nil
	}
	return cooledBranchReader{reader, m}
}

func cooled[T any](r cooledBranchReader, read func() (T, error)) (T, error) {
	r.m.mu.Lock()
	until := r.m.branchCooldown[r.reader]
	r.m.mu.Unlock()
	if now := r.m.config.Now(); now.Before(until) {
		var none T
		return none, reviewprovider.RetainedGitHubRateLimit("GitHub's last rate limit on watched branch reads has not ended; nothing was sent.", int64((until.Sub(now)+time.Second-1)/time.Second),
			reviewprovider.RetryTimingEvidence{State: "proven", ObservedAt: now.UTC(), NotBefore: until})
	}
	value, err := read()
	var limited *reviewprovider.Error
	if errors.As(err, &limited) && limited.Code == "provider_rate_limited" {
		now := r.m.config.Now()
		until = now.Add(branchCooldownDefault)
		if given := limited.RetryTiming; given.State == "proven" && given.NotBefore.After(now) {
			until = given.NotBefore
		}
		r.m.mu.Lock()
		if r.m.branchCooldown == nil {
			r.m.branchCooldown = map[BranchCIReader]time.Time{}
		}
		r.m.branchCooldown[r.reader] = until
		r.m.mu.Unlock()
	}
	return value, err
}

func (r cooledBranchReader) BranchHead(ctx context.Context, repository, branch string) (string, error) {
	return cooled(r, func() (string, error) { return r.reader.BranchHead(ctx, repository, branch) })
}

func (r cooledBranchReader) CIResults(ctx context.Context, repository, head string) (reviewprovider.CIResultInventory, error) {
	return cooled(r, func() (reviewprovider.CIResultInventory, error) { return r.reader.CIResults(ctx, repository, head) })
}

func (r cooledBranchReader) ActionsRunsForHead(ctx context.Context, repository string, repositoryID int64, head string) (reviewprovider.ActionsHeadInventory, error) {
	return cooled(r, func() (reviewprovider.ActionsHeadInventory, error) {
		return r.reader.ActionsRunsForHead(ctx, repository, repositoryID, head)
	})
}

func (r cooledBranchReader) ActionsRunAttempt(ctx context.Context, run reviewprovider.ActionsHeadRun) (reviewprovider.ActionsAttempt, error) {
	return cooled(r, func() (reviewprovider.ActionsAttempt, error) { return r.reader.ActionsRunAttempt(ctx, run) })
}

func (r cooledBranchReader) FirstParent(ctx context.Context, repository, sha string) (string, error) {
	return cooled(r, func() (string, error) { return r.reader.FirstParent(ctx, repository, sha) })
}

func (r cooledBranchReader) ScheduledRuns(ctx context.Context, repository string, repositoryID int64, branch string) (reviewprovider.ScheduledRunPage, error) {
	return cooled(r, func() (reviewprovider.ScheduledRunPage, error) {
		return r.reader.ScheduledRuns(ctx, repository, repositoryID, branch)
	})
}

func (r cooledBranchReader) ScheduleSettled(ctx context.Context, repository string, repositoryID int64, branch, file string, failedAt time.Time) (bool, error) {
	return cooled(r, func() (bool, error) {
		return r.reader.ScheduleSettled(ctx, repository, repositoryID, branch, file, failedAt)
	})
}
