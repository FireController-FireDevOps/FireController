// Package maintenance names every clean-up the service's regular database pass
// runs, so tests exercise the same list the daemon does.
package maintenance

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/inbox"
	"github.com/FireController-FireDevOps/FireController/internal/retention"
	"github.com/FireController-FireDevOps/FireController/internal/reviewexec"
	"github.com/FireController-FireDevOps/FireController/internal/reviewruntime"
)

// Passes adds the clean-ups that need other packages to config.
func Passes(store *core.Store, dataDir string, config retention.Config) retention.Config {
	// Review capture files are removed with the database maintenance pass:
	// superseded Hosted polls after 72 hours, and every Hosted and CLI capture
	// of a finished review after 30 days. Findings and evidence rows stay.
	capturesDir := filepath.Join(dataDir, "hosted-review-captures")
	config.Captures = func(ctx context.Context, now time.Time) (int64, error) {
		var hosted int64
		if _, statErr := os.Lstat(capturesDir); statErr == nil {
			captures, err := reviewruntime.NewHostedCaptureStore(capturesDir)
			if err != nil {
				return 0, err
			}
			hosted, err = reviewruntime.PruneHostedCaptures(ctx, store, captures, now)
			if err != nil {
				return hosted, err
			}
		} else if !errors.Is(statErr, os.ErrNotExist) {
			return 0, statErr
		} else {
			// An absent root may be a different filesystem view, not proof
			// that files in the durable release journal have been removed.
			var pending bool
			if err := store.DB().QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM review_hosted_capture_releases)").Scan(&pending); err != nil {
				return 0, err
			}
			if pending {
				return 0, errors.New("released Hosted capture directory unavailable")
			}
		}
		cli, err := reviewruntime.PruneCLICaptures(ctx, store, dataDir, now)
		return hosted + cli, err
	}
	config.Internals = func(ctx context.Context, cutoff time.Time, dryRun bool) (map[string]int64, error) {
		counts, err := reviewexec.PruneReviewInternals(ctx, store, cutoff, dryRun)
		if err != nil {
			return counts, err
		}
		// Recover the pass time so replay keeps its own seven days even when
		// the configured message horizon changes or a pass uses a test clock.
		horizon := config.ReviewInternals
		if horizon == 0 {
			horizon = retention.DefaultReviewInternals
		}
		replayCutoff := cutoff.Add(horizon).Add(-7 * 24 * time.Hour)
		messages, err := inbox.PruneConversationsBefore(ctx, store, cutoff, replayCutoff, dryRun)
		for table, n := range messages {
			counts[table] += n
		}
		return counts, err
	}
	return config
}
