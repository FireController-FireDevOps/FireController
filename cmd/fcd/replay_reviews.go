package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/reviewexec"
	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
	"github.com/FireController-FireDevOps/FireController/internal/reviewruntime"
)

const (
	replayResultsVersion     = 1
	maxReplayResultsBytes    = 64 << 20
	maxReplayRegressionsShow = 20
)

type replayResults struct {
	Version  int                           `json:"version"`
	Outcomes []reviewruntime.ReplayOutcome `json:"outcomes"`
}

type replaySummary struct {
	State    string `json:"state"` // baseline, passed or regressed
	Replayed int    `json:"replayed"`
	Imported int    `json:"imported"`
	Differs  int    `json:"differs"`
	Missing  int    `json:"missing"`
	Skipped  int    `json:"skipped"`
	// SkippedPolls is the part of Skipped that a later capture of the same review covers.
	SkippedPolls int `json:"skipped_polls"`
	// EndingsSeconds is how long the saved replies and every review's ending took.
	EndingsSeconds float64 `json:"endings_seconds"`
	Unavailable    int     `json:"unavailable"`
	// SavedReplies counts GitHub's own Actions, check and status replies read.
	SavedReplies int `json:"saved_replies"`
	reviewruntime.ReplayComparison
	RegressionCount int     `json:"regression_count"`
	Seconds         float64 `json:"seconds"`
}

// runReplayReviewsCommand reads the retained provider captures with this build
// and compares the result with the last deployed build's (docs/review-replay.md).
// Deploys run it on the migrated snapshot copy; it opens no provider client and
// only reads the live capture directories.
func runReplayReviewsCommand(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("fcd replay-reviews", flag.ContinueOnError)
	flags.SetOutput(stderr)
	dataDir := flags.String("data-dir", "", "private migrated copy of the data directory (required)")
	captures := flags.String("captures-dir", "", "data directory holding the retained captures, read only (required)")
	baseline := flags.String("baseline", "", "results of the last deployed build; omitted or missing records a first baseline")
	results := flags.String("results", "", "new private results file (required)")
	window := flags.Duration("window", 14*24*time.Hour, "replay captures observed within this time")
	budget := flags.Duration("budget", 90*time.Second, "stop after this time; the polls between a review's start and end are skipped first")
	workers := flags.Int("workers", 1, "captures replayed at once")
	if flags.Parse(args) != nil || flags.NArg() != 0 || *dataDir == "" || *captures == "" || *results == "" || *window <= 0 || *budget <= 0 || *workers < 1 || *workers > 16 {
		diagnostic(stderr, "configuration_invalid", "Use: fcd replay-reviews --data-dir COPY --captures-dir DIR --results FILE [--baseline FILE] [--window DURATION] [--budget DURATION] [--workers N].")
		return 2
	}
	started := time.Now()
	prior, err := readReplayResults(*baseline)
	if err != nil {
		diagnostic(stderr, "configuration_invalid", "The replay baseline is unreadable; remove it to record a new one.")
		return 3
	}
	store, err := openGuardedDaemonStore(ctx, *dataDir)
	if err != nil {
		diagnosticError(stderr, err)
		return 3
	}
	defer store.Close()
	engine, err := reviewexec.New(store, nil)
	if err != nil {
		diagnosticError(stderr, err)
		return 3
	}
	var hosted *reviewruntime.HostedCaptureStore
	var cli *reviewruntime.CaptureStore
	if path := filepath.Join(*captures, "hosted-review-captures"); replayDirectory(path) {
		if hosted, err = reviewruntime.NewHostedCaptureStore(path); err != nil {
			diagnosticError(stderr, err)
			return 3
		}
	}
	if path := filepath.Join(*captures, "review-captures"); replayDirectory(path) {
		if cli, err = reviewruntime.NewCaptureStore(path); err != nil {
			diagnosticError(stderr, err)
			return 3
		}
	}
	bounded, cancel := context.WithTimeout(ctx, *budget)
	defer cancel()
	// The review captures use up the budget, so these few seconds come first.
	savedReplies, saved, err := replaySavedReplies(bounded, filepath.Join(*captures, "github-conditional-cache"))
	if err != nil {
		diagnosticError(stderr, err)
		return 3
	}
	report, err := reviewruntime.ReplayRetained(bounded, store.DB(), engine, hosted, cli, started.Add(-*window), *workers)
	if err != nil {
		diagnosticError(stderr, err)
		return 3
	}
	report.Outcomes = append(report.Outcomes, savedReplies...)
	summary := replaySummary{SavedReplies: saved, State: "passed", Replayed: len(report.Outcomes) - len(savedReplies), Missing: report.Missing, Skipped: report.Skipped, SkippedPolls: report.SkippedPolls, Unavailable: report.Unavailable,
		ReplayComparison: reviewruntime.CompareReplay(prior, report.Outcomes)}
	for _, outcome := range report.Outcomes {
		if outcome.Imported {
			summary.Imported++
		}
		if outcome.Differs {
			summary.Differs++
		}
	}
	if !report.EndingsRead.IsZero() {
		summary.EndingsSeconds = report.EndingsRead.Sub(started).Seconds()
	}
	summary.RegressionCount = len(summary.Regressions)
	if summary.RegressionCount > 0 {
		summary.State = "regressed"
		summary.Regressions = summary.Regressions[:min(summary.RegressionCount, maxReplayRegressionsShow)]
	} else if len(prior) == 0 {
		summary.State = "baseline"
	}
	outcomes := report.Outcomes
	for _, outcome := range prior {
		// Keep the last known reading of a capture this run did not reach.
		if report.Unreached[outcome.Key()] {
			outcomes = append(outcomes, outcome)
		}
	}
	if err := writeReplayResults(*results, outcomes); err != nil {
		diagnostic(stderr, "storage_unavailable", "The replay results could not be written.")
		return 3
	}
	summary.Seconds = time.Since(started).Seconds()
	if err := json.NewEncoder(stdout).Encode(summary); err != nil {
		return 3
	}
	return 0
}

// replaySavedReplies reads the CI replies the live service last got from
// GitHub, one outcome per kind. The replies change between deploys, so the
// kind, not the reply, is what a build is held to.
func replaySavedReplies(ctx context.Context, directory string) ([]reviewruntime.ReplayOutcome, int, error) {
	files, err := filepath.Glob(filepath.Join(directory, "*.gob"))
	if err != nil {
		return nil, 0, err
	}
	total := 0
	var outcomes []reviewruntime.ReplayOutcome
	for _, file := range files {
		kinds, err := reviewprovider.ReadSavedReplies(ctx, file)
		if ctx.Err() != nil {
			return nil, 0, ctx.Err()
		}
		if err != nil {
			// The service writes the cache itself and starts empty when it is unusable.
			continue
		}
		name := strings.TrimSuffix(filepath.Base(file), ".gob")
		for _, kind := range kinds {
			total += kind.Read + kind.Refused
			outcome := reviewruntime.ReplayOutcome{Attempt: "saved-replies/" + name, Capture: "/" + kind.Kind, Channel: "github", Proven: kind.Refused == 0, State: "read"}
			if kind.Refused > 0 {
				outcome.State = fmt.Sprintf("refused %d of %d, such as %s", kind.Refused, kind.Read+kind.Refused, kind.First)
			}
			outcomes = append(outcomes, outcome)
		}
	}
	return outcomes, total, nil
}

func replayDirectory(path string) bool {
	info, err := os.Lstat(path)
	return err == nil && info.IsDir()
}

func readReplayResults(path string) ([]reviewruntime.ReplayOutcome, error) {
	if path == "" {
		return nil, nil
	}
	file, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer file.Close()
	var retained replayResults
	if err := json.NewDecoder(io.LimitReader(file, maxReplayResultsBytes)).Decode(&retained); err != nil {
		return nil, err
	}
	if retained.Version != replayResultsVersion {
		return nil, nil
	}
	return retained.Outcomes, nil
}

func writeReplayResults(path string, outcomes []reviewruntime.ReplayOutcome) error {
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	err = json.NewEncoder(file).Encode(replayResults{Version: replayResultsVersion, Outcomes: outcomes})
	return errors.Join(err, file.Close())
}
