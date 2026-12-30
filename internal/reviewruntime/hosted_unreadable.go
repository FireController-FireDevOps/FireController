package reviewruntime

import (
	"context"
	"log/slog"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
)

const hostedUnreadableInterval = 5 * time.Minute

// unreadableLoop asks GitHub about Hosted reviews whose own records are
// damaged, so that most of them end without the coordinator.
func (d *HostedDriver) unreadableLoop(ctx context.Context) {
	timer := time.NewTimer(time.Minute)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
		d.checkUnreadableRuns(ctx, d.recoveryReader())
		timer.Reset(hostedUnreadableInterval)
	}
}

func (d *HostedDriver) checkUnreadableRuns(ctx context.Context, reader hostedCheckReader) {
	runs, err := d.engine.UnreadableHostedRuns(ctx, d.capability.ID)
	if err != nil {
		if ctx.Err() == nil {
			slog.Warn("damaged hosted reviews not listed", "error", err)
		}
		return
	}
	for _, run := range runs {
		// Without the time it was asked for, any check on the head counts.
		seen, err := reader.ObserveHostedCheck(reviewprovider.WithGitHubCaller(ctx, "hosted_recovery"), run.Repository, run.HeadSHA, run.SentAt, time.Time{}, 0)
		if err != nil || seen.State != "idle" {
			continue // Unknown or still running.
		}
		if _, err := d.engine.EndQuietHostedRun(ctx, run, seen.CompletedAt, seen.ObservedAt); err != nil && ctx.Err() == nil {
			slog.Warn("damaged hosted review not ended", "error", err)
		}
	}
}
