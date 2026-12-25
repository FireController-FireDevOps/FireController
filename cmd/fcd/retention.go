package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/retention"
	"github.com/FireController-FireDevOps/FireController/internal/reviewexec"
	"github.com/FireController-FireDevOps/FireController/internal/reviewruntime"
)

func startRetentionWorker(ctx context.Context, store *core.Store, dataDir string, cfg retention.Config, stderr io.Writer) <-chan struct{} {
	configureHostedCapturePruning(&cfg, func(ctx context.Context, now time.Time) (int64, bool, error) {
		dir := filepath.Join(dataDir, "hosted-review-captures")
		var hosted int64
		var hostedErr error
		if _, err := os.Lstat(dir); err == nil {
			captures, err := reviewruntime.NewHostedCaptureStore(dir)
			if err == nil {
				hosted, err = reviewruntime.PruneHostedCaptures(ctx, store, captures, now)
			}
			hostedErr = err
		} else if !errors.Is(err, os.ErrNotExist) {
			hostedErr = err
		} else {
			// An absent root is not an absence witness for outstanding
			// released files; it may be a different filesystem view.
			var pending bool
			hostedErr = store.DB().QueryRowContext(ctx, `SELECT EXISTS(
 SELECT 1 FROM review_hosted_capture_releases)`).Scan(&pending)
			if hostedErr == nil && pending {
				hostedErr = errors.New("released Hosted capture directory unavailable")
			}
		}
		cli, cliErr := reviewruntime.PruneCLICaptures(ctx, store, dataDir, now)
		return hosted + cli, hostedErr == nil, errors.Join(hostedErr, cliErr)
	}, func(ctx context.Context, cutoff time.Time, dryRun bool) (map[string]int64, error) {
		result, err := reviewexec.PruneHostedObservations(ctx, store, cutoff, dryRun)
		return map[string]int64{
			"review_hosted_observations":     result.Observations,
			"review_hosted_capture_releases": result.Releases,
			"events":                         result.Events,
		}, err
	})
	return retention.Run(ctx, store, cfg, func(report retention.Report) {
		_ = json.NewEncoder(stderr).Encode(struct {
			Event        string `json:"event"`
			FailurePhase string `json:"failure_phase,omitempty"`
			FailureClass string `json:"failure_class,omitempty"`
			retention.Report
		}{"retention_pass", report.HistoryFailurePhase, report.HistoryFailureClass, report})
	}, func(error) {
		diagnostic(stderr, "retention_unavailable", "Database retention could not finish under the shared backup phase lease.")
	})
}

// configureHostedCapturePruning couples steps in retention.Run's serial pass.
// CLI capture errors stay independent of the Hosted sweep's witness.
func configureHostedCapturePruning(cfg *retention.Config,
	sweep func(context.Context, time.Time) (int64, bool, error),
	prune func(context.Context, time.Time, bool) (map[string]int64, error),
) {
	var hostedConfirmed bool
	cfg.Captures = func(ctx context.Context, now time.Time) (int64, error) {
		var n int64
		var err error
		n, hostedConfirmed, err = sweep(ctx, now)
		return n, err
	}
	cfg.Internals = func(ctx context.Context, cutoff time.Time, dryRun bool) (map[string]int64, error) {
		// Keep the durable retry records when the Hosted file sweep did not
		// finish. Dry run does not remove records and needs no file witness.
		if !dryRun {
			confirmed := hostedConfirmed
			hostedConfirmed = false
			if !confirmed {
				return nil, nil
			}
		}
		return prune(ctx, cutoff, dryRun)
	}
}
