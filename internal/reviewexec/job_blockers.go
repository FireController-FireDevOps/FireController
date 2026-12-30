package reviewexec

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
)

type pullBlockerObserver func(context.Context, *sql.Tx, string, int64, int64, string, string) error

// WithPullBlockerObserver wires verified lifecycle results into jobs without
// making a job wait a review queue entry or enabling provider execution.
func WithPullBlockerObserver(observer pullBlockerObserver) EngineOption {
	return func(e *Engine) { e.pullBlockerObserver = observer }
}

func (e *Engine) settleObservedPullBlockers(ctx context.Context, tx *sql.Tx, target lifecycleTarget, gen uint64, state, proof string) error {
	if e.pullBlockerObserver == nil || state == "open" && proof == "" ||
		gen != e.syncedPulls.generation(target.repository, target.number) {
		return nil
	}
	return e.pullBlockerObserver(ctx, tx, target.project, target.repository, target.number, state, proof)
}

func jobBlockerCIProof(plan SourcePlan, observation reviewprovider.CIObservation) string {
	return fmt.Sprintf("gate %s head %s base %s checked %s", plan.Repository.DefaultBranch, plan.Pull.HeadSHA, plan.Pull.BaseSHA, observation.SelectedCommitSHA)
}

// Unqueued pull requests use the existing project/account reservation,
// metadata and required-CI collectors. Their observations change only jobs.
func (e *Engine) observeBlockerOnly(ctx context.Context, target lifecycleTarget, s *lifecycleSchedule) error {
	ctx = reviewprovider.WithGitHubTarget(reviewprovider.WithGitHubCaller(ctx, "job_blockers"), target.repository, target.number)
	state, head := "", ""
	var providerErr error
	defer func() { s.finish(target, state, head, false, false, providerErr) }()
	var bound bool
	err := e.readAdmission(ctx, func(ctx context.Context, tx *sql.Tx) error {
		var err error
		bound, err = e.lifecycleBinding(ctx, tx, target)
		return err
	})
	if err != nil || !bound {
		return err
	}
	gen := e.syncedPulls.generation(target.repository, target.number)
	readCtx, cancel := context.WithTimeout(reviewprovider.WithSharedPullRead(ctx), 15*time.Second)
	pull, repo, err := readLifecyclePull(readCtx, target)
	cancel()
	if err != nil {
		providerErr = err
		return nil
	}
	if !sameTarget(pull, target.repository, target.number) || pull.State != "open" && pull.State != "closed" || pull.Merged && pull.State != "closed" {
		providerErr = &reviewprovider.Error{Code: "provider_invalid_response"}
		return nil
	}
	head, state = pull.HeadSHA, pull.State
	proof := ""
	if pull.Merged {
		state = "merged"
	}
	if state == "open" && target.lane == lifecycleEnrichment {
		plan := SourcePlan{Repository: repo, Pull: pull, ObservedAt: stamp()}
		ciCtx, cancel := context.WithTimeout(ctx, reviewprovider.CIObservationTimeout)
		observation, reason, err := observeLifecycleCIGate(ciCtx, target.reader, plan)
		cancel()
		if err != nil {
			providerErr = err
			return nil
		}
		if reason == "" && observation.State == "satisfied" {
			proof = jobBlockerCIProof(plan, observation)
		}
	}
	if ctx.Err() != nil || state == "open" && proof == "" {
		return nil
	}
	return retrySourceRefreshLocal(ctx, func() error {
		return e.store.BackgroundWrite(ctx, func(ctx context.Context, tx *sql.Tx) error {
			bound, err := e.lifecycleBinding(ctx, tx, target)
			if err != nil || !bound {
				return err
			}
			return e.settleObservedPullBlockers(ctx, tx, target, gen, state, proof)
		})
	})
}

func lifecycleBlockerKind(lane lifecycleLane) string {
	if lane == lifecycleMetadata {
		return "pr_merged"
	}
	return "ci"
}
