package main

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/retention"
)

func TestHostedPruningWaitsForItsCaptureSweep(t *testing.T) {
	var cfg retention.Config
	var confirmed bool
	var sweepErr error
	var applied, previewed int
	configureHostedCapturePruning(&cfg, func(context.Context, time.Time) (int64, bool, error) {
		return 1, confirmed, sweepErr
	}, func(_ context.Context, _ time.Time, dryRun bool) (map[string]int64, error) {
		if dryRun {
			previewed++
		} else {
			applied++
		}
		return map[string]int64{"review_hosted_capture_releases": 1}, nil
	})
	now := time.Unix(1, 0)
	pass := func(witness bool, issue error) {
		t.Helper()
		confirmed, sweepErr = witness, issue
		if n, err := cfg.Captures(t.Context(), now); n != 1 || err != issue {
			t.Fatalf("sweep result was not preserved: n=%d, err=%v", n, err)
		}
		if _, err := cfg.Internals(t.Context(), now, false); err != nil {
			t.Fatal(err)
		}
	}
	pass(false, errors.New("Hosted sweep incomplete"))
	if applied != 0 {
		t.Fatal("incomplete Hosted pass retired its retry records")
	}
	pass(true, errors.New("independent CLI sweep failure"))
	if applied != 1 {
		t.Fatal("confirmed Hosted pass was blocked by an unrelated CLI result")
	}
	pass(false, errors.New("Hosted sweep interrupted again"))
	if applied != 1 {
		t.Fatal("later pass reused earlier capture confirmation")
	}
	if _, err := cfg.Internals(t.Context(), now, true); err != nil || previewed != 1 || applied != 1 {
		t.Fatal("read-only preview required a file sweep")
	}
}
