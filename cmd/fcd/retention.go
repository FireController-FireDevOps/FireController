package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/benhook1013/FireController/internal/core"
	"github.com/benhook1013/FireController/internal/retention"
	"github.com/benhook1013/FireController/internal/reviewexec"
	"github.com/benhook1013/FireController/internal/reviewruntime"
)

func startRetentionWorker(ctx context.Context, store *core.Store, dataDir string, cfg retention.Config, stderr io.Writer) <-chan struct{} {
	cfg.Captures = func(ctx context.Context, now time.Time) (int64, error) {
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
		}
		cli, cliErr := reviewruntime.PruneCLICaptures(ctx, store, dataDir, now)
		return hosted + cli, errors.Join(hostedErr, cliErr)
	}
	cfg.Internals = func(ctx context.Context, cutoff time.Time, dryRun bool) (map[string]int64, error) {
		result, err := reviewexec.PruneHostedObservations(ctx, store, cutoff, dryRun)
		return map[string]int64{
			"review_hosted_observations":     result.Observations,
			"review_hosted_capture_releases": result.Releases,
			"events":                         result.Events,
		}, err
	}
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
