package reviewexec

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
	"github.com/FireController-FireDevOps/FireController/internal/reviews"
)

func (e *Engine) observeLifecycle(ctx context.Context, target lifecycleTarget, s *lifecycleSchedule) (result error) {
	if target.watch != nil {
		return e.observeCIWatch(ctx, target, s)
	}
	if target.lane == lifecycleMetadata {
		ctx = reviewprovider.WithGitHubCaller(ctx, "lifecycle_metadata")
	} else {
		caller := "lifecycle_enrichment_periodic"
		if target.forceCI {
			caller = "lifecycle_enrichment_hint"
		} else if target.due.head != target.due.enrichmentHead || target.due.baseSHA != target.due.enrichmentBaseSHA || target.due.baseRef != target.due.enrichmentBaseRef {
			caller = "lifecycle_enrichment_comparison"
		}
		ctx = reviewprovider.WithGitHubCaller(ctx, caller)
	}
	ctx = reviewprovider.WithGitHubTarget(ctx, target.repository, target.number)
	state, head := "", ""
	var providerErr error
	ciCollected := false
	published := false
	defer func() {
		if result != nil {
			// No health success may survive a rolled-back write. Isolate only
			// errors explicitly attributed to this project's configuration or
			// this PR's display metadata, never arbitrary history corruption.
			published = false
		}
		if providerErr == nil && lifecycleLocalErrorCode(result) != "" {
			providerErr = result
		}
		s.finish(target, state, head, ciCollected, published, providerErr)
		if target.ciPreparedBatch {
			outcome := batchDiscardedMember
			if published && result == nil && ciCollected {
				outcome = batchPublishedMember
			}
			s.batching.record(s.options.Now(), outcome)
		}
		if ctx.Err() == nil && lifecycleStoredStateCode(result, target.project, target.number) != "" {
			s.holdStoredState(target.project, target.number, target.lane, target.wakeComparison, result)
			result = nil
		}
		// Diagnostics must follow all result and protective-hold decisions:
		// their bounded wait may expire the parent context.
		s.observeCadenceShadow()
		e.observeCadenceDemand(ctx, s)
	}()
	// Recheck selected configuration before provider work. A pause-only change
	// is intentionally harmless; changing repository, enrollment or capability holds.
	var bound bool
	err := e.readAdmission(ctx, func(ctx context.Context, tx *sql.Tx) error {
		var err error
		bound, err = e.lifecycleBinding(ctx, tx, target)
		return err
	})
	if err != nil || !bound {
		return err
	}
	shared := e.beginLifecycleCIShare(ctx, target, s)
	var sharedItem CIWatchItem
	sharedValid := false
	if shared != nil {
		defer func() {
			if !published || result != nil || !sharedValid {
				shared.entry.cancel()
			}
			s.finishCIWatch(shared.ctx, target, shared, sharedItem, nil, false)
		}()
	}
	var pull reviewprovider.Pull
	var repo reviewprovider.Repository
	observedAt := ""
	readStarted := ""
	unavailableAction := ""
	var gen uint64
	if target.prepared != nil {
		pull, repo, err = target.prepared.pull, target.prepared.repo, target.prepared.err
		observedAt, gen = target.prepared.observedAt, target.prepared.gen
		readStarted = target.prepared.readStarted
		unavailableAction = target.prepared.unavailableMergeAction
	} else {
		gen = e.syncedPulls.generation(target.repository, target.number)
		// This PR response may serve the CI candidate's first read below.
		ctx = reviewprovider.WithSharedPullRead(ctx)
		readCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
		readStarted = stamp()
		pull, repo, err = readLifecyclePull(readCtx, target)
		cancel()
		observedAt = stamp()
	}
	// Batched (prepared) and single reads alike feed review selection.
	if err == nil && sameTarget(pull, target.repository, target.number) {
		stored := pull
		defer func() {
			if result == nil && providerErr == nil {
				e.syncedPulls.store(gen, stored, time.Now())
			}
		}()
	}
	if err != nil {
		providerErr = err
		return nil
	}
	if !sameTarget(pull, target.repository, target.number) || pull.State != "open" && pull.State != "closed" || pull.Merged && pull.State != "closed" || pull.ChangedFiles < 0 || strings.TrimSpace(pull.Title) == "" {
		providerErr = &reviewprovider.Error{Code: "provider_invalid_response"}
		return nil
	}
	plan := SourcePlan{Repository: repo, Pull: pull, ObservedAt: observedAt}
	display := sourceDisplayPull(plan)
	// Reject invalid display fields before claiming a current comparison or
	// doing enrichment. The publisher can omit invalid records in a batch,
	// but a skipped PR must never count as a successful lifecycle observation.
	if !reviews.ValidSourceDisplayMetadata(display) {
		providerErr = &reviewprovider.Error{Code: "provider_invalid_response"}
		return nil
	}
	state, head = display.State, pull.HeadSHA
	mergeability := pull.Mergeability
	if mergeability != "mergeable" && mergeability != "conflicting" {
		mergeability = "unknown"
	}
	mergeState := pull.MergeStateStatus
	switch mergeState {
	case "BEHIND", "BLOCKED", "CLEAN", "DIRTY", "DRAFT", "HAS_HOOKS", "UNKNOWN", "UNSTABLE":
	default:
		mergeState = "UNKNOWN"
	}
	target.due.baseSHA, target.due.baseRef = pull.BaseSHA, pull.BaseRef
	if target.lane == lifecycleMetadata {
		movedHeadRetired := false
		var terminalRetired []string
		var terminalAfter string
		err = retrySourceRefreshLocal(ctx, func() error {
			movedHeadRetired = false
			terminalRetired, terminalAfter = nil, ""
			published = false
			return e.store.BackgroundWrite(ctx, func(ctx context.Context, tx *sql.Tx) error {
				bound, err := e.lifecycleBinding(ctx, tx, target)
				if err != nil || !bound {
					return err
				}
				current, err := readLifecycleComparison(ctx, tx, target.project, target.number)
				if err != nil || current != target.comparison {
					return err
				}
				// Enrichment may update CI while this cheap provider read runs.
				// Re-pin that unchanged comparison instead of losing this poll.
				pins, err := reviews.PinSourceMetadata(ctx, tx, target.project, []int64{target.number})
				if err != nil {
					return err
				}
				publication, err := reviews.PublishSourceStatus(ctx, tx, core.Scope{ProjectID: target.project, PrincipalID: "service-lifecycle-sync"}, target.repository, pins, []reviews.SourceStatus{{
					Pull: display, Mergeability: mergeability, MergeStateStatus: mergeState,
					AutoMerge: sourceAutoMerge(pull), AutoMergeObserved: true, UnavailableMergeAction: unavailableAction,
				}})
				if err == nil {
					err = e.settleObservedPullBlockers(ctx, tx, target, gen, display.State, "")
				}
				if err == nil && display.State == "open" {
					retired, retireErr := e.retireMovedAutomatic(ctx, tx, target.project, target.number, pull.HeadSHA, observedAt)
					if err = retireErr; retired > 0 {
						movedHeadRetired = true
					}
				} else if err == nil && len(publication.InvalidPulls) == 0 && readStarted != "" {
					retained, readErr := readLifecycleComparison(ctx, tx, target.project, target.number)
					err = readErr
					if err == nil && retained == (lifecycleComparison{pull.HeadSHA, pull.BaseSHA, pull.BaseRef, display.State}) {
						after := ""
						if current == retained {
							after = target.due.terminalRetireAfter
						}
						terminalRetired, terminalAfter, err = e.retireClosedTarget(ctx, tx, target.project, target.number, display.State, readStarted, after)
					}
				}
				published = err == nil
				return err
			})
		})
		if err == nil && published {
			target.due.successAt = s.options.Now()
			target.due.terminalRetireAfter = terminalAfter
			for _, id := range terminalRetired {
				e.notifyOperation(id)
			}
			if movedHeadRetired || len(terminalRetired) > 0 {
				select {
				case e.wake <- struct{}{}:
				default:
				}
			}
		}
		return err
	}
	// A fresh enrichment read is not permission to move the stored comparison.
	// Let the independent metadata lane publish movement first, then collect
	// expensive evidence for exactly that retained comparison.
	err = e.readAdmission(ctx, func(ctx context.Context, tx *sql.Tx) error {
		var err error
		bound, err = e.lifecycleEnrichmentCurrent(ctx, tx, &target, lifecycleComparison{head, pull.BaseSHA, pull.BaseRef, state})
		return err
	})
	if err != nil || !bound {
		return err
	}
	ciState := ""
	var ciObserved *reviewprovider.CIObservation
	ciReason := ""
	// CI is less frequent than lifecycle reads. Same-comparison retained status
	// is not refreshed by a cheap poll; a new head always requires fresh evidence.
	collectCI := state == "open" && (target.forceCI || target.due.ciHead != head || target.due.ciBaseSHA != pull.BaseSHA || target.due.ciBaseRef != pull.BaseRef || !s.options.Now().Before(target.due.ci))
	ciProof := ""
	if collectCI {
		// Retain an existing webhook alias on failed collection only for the same comparison.
		if target.due.ciHead != head || target.due.ciBaseSHA != pull.BaseSHA || target.due.ciBaseRef != pull.BaseRef {
			target.due.ciCommit = ""
		}
		ciCollected = true
		ciState = "unknown"
		ciReason = "ci_reader_unavailable"
		target.due.ciGateRef, target.due.ciGateState = "", ""
		target.due.ciRequiredChecks, target.due.ciFailedChecks = 0, 0
		target.due.ciReviewCheck = ""
		target.due.ciTiming = ciTimingWindow{}
		target.due.ciRequiredNames = ""
		ciCtx, ciCancel := context.WithTimeout(ctx, reviewprovider.CIObservationTimeout)
		ciCtx = reviewprovider.WithGitHubDispatchBudget(ciCtx, ctx)
		observation, reason, readErr := observeLifecycleCIGateWithCohort(ciCtx, target.reader, plan, target.cohort)
		if target.cohort == nil {
			reviewprovider.LogGitHubCollectionTiming(ciCtx, "single", 1, readErr)
		}
		if readErr != nil {
			providerErr = readErr
			ciReason = sourceCIErrorReason(ciCtx, readErr)
			// A periodic read that fails is not evidence that CI changed. Publish
			// no CI fact so the stored verdict survives only for the unchanged
			// head/base; ciError marks it stale. A webhook-forced collection was
			// told CI moved, so it still clears the old verdict.
			if !target.forceCI {
				ciState = ""
			}
		} else if reason != "" {
			ciReason = reason
		} else {
			target.due.ciGateRef = repo.DefaultBranch
			target.due.ciCommit = observation.SelectedCommitSHA
			summary := summarizeSourceCI(observation)
			ciReason = summary.Reason
			target.due.ciRequiredChecks, target.due.ciFailedChecks = summary.Required, summary.Failed
			target.due.ciReviewCheck = ciReviewCheck(observation, pull.BaseRef)
			if observation.Authority.State == "complete" && observation.Authority.Checks != nil {
				names := "\x00"
				for _, check := range observation.Authority.Checks {
					names += check.Context + "\x00"
				}
				target.due.ciRequiredNames = names
			}
			if ciReason == "" && observation.State == "unproven" {
				ciReason = "ci_unproven"
			}
			ciState = sourceCIQueueState(observation.State)
			ciObserved = &observation
			if observation.State == "satisfied" {
				ciProof = jobBlockerCIProof(plan, observation)
			}
			if CIWaitingForRequiredWorkflow(observation) {
				ciState, ciReason = "pending", "ci_required_check_awaiting_workflow"
			}
			if ciReason == "ci_required_check_missing" && mergeability != "conflicting" {
				next, err := lifecycleCIReason(ciCtx, e.pullMergeProviders[target.configuration.CapabilityID], observation)
				if reviewprovider.GitHubBackoffEligible(err) {
					providerErr = err
				}
				ciReason = next
			}
			target.due.ciGateState = ciState
			if ciState == "pending" || observation.State == "satisfied" {
				target.due.ciTiming = requiredCITiming(target.project, observation)
				target.due.ciTiming.Fingerprint = target.fingerprint
				if target.due.ciTiming.CanQueue && pull.HeadRepositoryID == target.repository && pull.HeadRef != "" {
					target.due.ciTiming.Push = ciPushKey{pull.HeadRepositoryID, pull.HeadRef, head}
				}
			}
			if shared != nil {
				sharedItem, sharedValid = lifecycleCIWatchItem(target.project, observation)
			}
		}
		ciCancel()
	}
	if ctx.Err() != nil {
		return nil
	}
	var external []reviewprovider.ExternalHostedRun
	var hostedCollected bool
	var externalErr error
	// Hosted history is collected by PR and attributed to each review's own
	// retained head. A moving base can invalidate CI, but does not invalidate
	// an otherwise current inventory of the same head and lifecycle state.
	hostedDue := head != target.due.hostedHead || state != target.due.hostedState || target.due.hostedError != "" ||
		!s.options.Now().Before(target.due.hostedCheckedAt.Add(healthyHostedInterval))
	if !target.ciOnly && hostedDue {
		external, hostedCollected, externalErr = collectExternalHosted(ctx, target, repo.FullName, providerErr)
	}
	if externalErr != nil && (providerErr == nil || lifecycleProviderDelay(externalErr, 0) > lifecycleProviderDelay(providerErr, 0)) {
		providerErr = externalErr
	}
	if ctx.Err() != nil {
		return nil
	}
	// Read which jobs ran before the write below: it holds the only writer.
	var noMachine []string
	rerunning := false
	if ciObserved != nil && (settledHeadCI(*ciObserved, true).State == "failure" || settledHeadCI(*ciObserved, false).State == "failure") {
		var branch string
		if err := e.store.BackgroundRead(ctx, func(ctx context.Context, tx *sql.Tx) (err error) {
			branch, err = integrationBranch(ctx, tx, target.project)
			return err
		}); err != nil {
			return err
		}
		if settledHeadCI(*ciObserved, branch != "").State == "failure" {
			noMachine, rerunning = jobsWithoutMachine(ctx, target.reader, *ciObserved, branch != "", s.options.Now())
		}
	}
	externalDeferred, externalAdded := false, false
	collectionErr := providerErr
	err = retryLifecyclePublication(ctx, func(appendLimit int) error {
		externalDeferred, externalAdded = false, false
		providerErr = collectionErr
		published = false
		return e.store.BackgroundWrite(ctx, func(ctx context.Context, tx *sql.Tx) error {
			bound, err := e.lifecycleBinding(ctx, tx, target)
			if err != nil || !bound {
				return err
			}
			bound, err = e.lifecycleEnrichmentCurrent(ctx, tx, &target, lifecycleComparison{head, pull.BaseSHA, pull.BaseRef, state})
			if err != nil || !bound {
				return err
			}
			var ciResult reviews.CIResult
			if ciObserved != nil {
				branch, err := integrationBranch(ctx, tx, target.project)
				if err != nil {
					return err
				}
				settled := settledHeadCI(*ciObserved, branch != "")
				if settled.State == "failure" && rerunning {
					settled = headCIResult{}
				}
				ciResult = reviews.CIResult{State: settled.State, Unchanged: settled.Unchanged}
				if settled.State == "failure" {
					ciResult.NoMachine = noMachine
				}
				if settled.State != "" {
					ciResult.Answered, ciResult.Waiting = s.openCIWaiters(target, *ciObserved, settled.State)
				}
			}
			_, err = reviews.PublishSourceStatus(ctx, tx, core.Scope{ProjectID: target.project, PrincipalID: "service-lifecycle-sync"}, target.repository, target.pins, []reviews.SourceStatus{{Pull: display, CIState: ciState, CI: ciResult, Mergeability: mergeability, MergeStateStatus: mergeState, AutoMerge: sourceAutoMerge(pull), AutoMergeObserved: true}})
			if err != nil {
				return err
			}
			if ciObserved != nil {
				if err = settleMergeCIRead(ctx, tx, target.project, target.number, display.HeadSHA, *ciObserved); err != nil {
					return err
				}
			}
			if err = e.settleObservedPullBlockers(ctx, tx, target, gen, display.State, ciProof); err != nil {
				return err
			}
			published = true
			if externalErr == nil && len(external) > 0 {
				if appendLimit == 0 {
					externalDeferred = true
					if providerErr == nil {
						providerErr = externalHostedUnproven()
					}
					return nil
				}
				runs, late, held, err := e.externalHostedInputs(ctx, tx, target, external, appendLimit)
				if err != nil {
					return err
				}
				if held && providerErr == nil {
					providerErr = externalHostedUnproven()
				}
				externalDeferred = held
				externalAdded = len(runs) > 0 || len(late) > 0
				if len(runs) > 0 {
					unsupported, err := publishExternalHostedInputsBounded(ctx, tx, target, runs, late, appendLimit)
					if unsupported && providerErr == nil {
						providerErr = externalHostedUnproven()
					}
					externalDeferred = externalDeferred || unsupported
					return err
				}
			}
			return nil
		})
	})
	if err == nil && externalAdded {
		e.wakeMergeGate() // A new result can hold the PR. A recovered one can clear it.
	}
	if err == nil && published {
		if collectCI {
			target.due.ciCheckedAt = s.options.Now()
			target.due.ciError = ciReason
		}
		if target.hostedRefusal != "" {
			target.due.hostedCheckedAt = s.options.Now()
			target.due.hostedError = target.hostedRefusal
		}
		if hostedCollected {
			target.due.hostedCheckedAt = s.options.Now()
			target.due.hostedHead, target.due.hostedState = head, state
			target.due.hostedError = lifecycleErrorCode(externalErr)
			if externalErr == nil && externalDeferred {
				target.due.hostedError = lifecycleErrorCode(externalHostedUnproven())
			}
		}
	}
	return err
}

// Try the configured name first, but trust only the ID in the provider's
// response. A renamed repository can be recovered through its stable ID.
func readLifecyclePull(ctx context.Context, target lifecycleTarget) (reviewprovider.Pull, reviewprovider.Repository, error) {
	if reader, ok := target.reader.(interface {
		PullWithRepository(context.Context, string, int64) (reviewprovider.Pull, reviewprovider.Repository, error)
	}); ok && repository.MatchString(target.repositoryName) {
		pull, repo, err := reader.PullWithRepository(ctx, target.repositoryName, target.number)
		if err == nil && repo.ID == target.repository && repository.MatchString(repo.FullName) {
			return pull, repo, nil
		}
		var failure *reviewprovider.Error
		if err != nil && !errors.Is(err, reviewprovider.ErrCombinedPullUnsupported) &&
			(!errors.As(err, &failure) || (failure.Code != "provider_not_found" && failure.Status != 301 && failure.Status != 302 && failure.Status != 307 && failure.Status != 308)) {
			return reviewprovider.Pull{}, reviewprovider.Repository{}, err
		}
	}
	repo, err := target.reader.Repository(ctx, target.repository)
	if err != nil {
		return reviewprovider.Pull{}, reviewprovider.Repository{}, err
	}
	if repo.ID != target.repository || !repository.MatchString(repo.FullName) {
		return reviewprovider.Pull{}, reviewprovider.Repository{}, &reviewprovider.Error{Code: "provider_invalid_response"}
	}
	pull, err := target.reader.Pull(ctx, repo.FullName, target.number)
	return pull, repo, err
}

func (e *Engine) lifecycleEnrichmentCurrent(ctx context.Context, tx *sql.Tx, target *lifecycleTarget, comparison lifecycleComparison) (bool, error) {
	current, err := readLifecycleComparison(ctx, tx, target.project, target.number)
	if err != nil || current != comparison {
		return false, err
	}
	pins, err := reviews.PinSourceMetadata(ctx, tx, target.project, []int64{target.number})
	currentPin := err == nil && len(pins) == 1 && pins[target.number] == target.pins[target.number]
	// A metadata-only publication invalidates the pin, not this CI request.
	// Preserve its generation with the existing attempt time so retry remains
	// throttled and still collects CI before the ordinary CI interval expires.
	target.retainCIHint = err == nil && len(pins) == 1 && !currentPin && target.forceCI && comparison == target.comparison
	return currentPin, err
}

// A locally expensive batch must not monopolize a scheduler worker by retrying
// the same rolled-back transaction forever. Reduce the append budget after an
// overload, ultimately retaining lifecycle metadata alone. Deferred external
// results remain discoverable at the next tick. Never repeat provider reads.
func retryLifecyclePublication(ctx context.Context, publish func(int) error) error {
	limit := 100
	return retrySourceRefreshLocal(ctx, func() error {
		err := publish(limit)
		var failure *core.Error
		if limit > 0 && errors.As(err, &failure) && failure.Code == "overloaded" {
			limit /= 2
		}
		return err
	})
}

func mustLifecycleTime(value string) time.Time {
	instant, _ := time.Parse(time.RFC3339Nano, value)
	return instant
}

func (e *Engine) lifecycleBinding(ctx context.Context, tx *sql.Tx, target lifecycleTarget) (bool, error) {
	c, err := readLifecycleConfiguration(ctx, tx, target.project)
	if err != nil {
		return false, err
	}
	var repo int64
	if err = tx.QueryRowContext(ctx, `SELECT github_repository_id FROM projects WHERE id=?`, target.project).Scan(&repo); err != nil {
		return false, err
	}
	cap, ok := e.capabilities[c.CapabilityID]
	if !ok || repo != target.repository || cap.Fingerprint != target.fingerprint || !sameSourceConfiguration(c, target.configuration) {
		return false, nil
	}
	if target.blockerOnly {
		var live bool
		err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM job_typed_blockers b
		JOIN jobs j ON j.project_id=b.project_id AND j.id=b.job_id
		WHERE b.project_id=? AND b.target_repository=? AND b.target_pull=? AND b.kind=? AND j.status<>'completed'
		AND NOT EXISTS(SELECT 1 FROM project_archives a WHERE a.project_id=b.project_id))`,
			target.project, target.repository, target.number, lifecycleBlockerKind(target.lane)).Scan(&live)
		return live, err
	}
	var visible bool
	if err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM review_current_pulls p WHERE p.project_id=? AND p.number=? AND NOT EXISTS(SELECT 1 FROM review_current_retired r WHERE r.project_id=p.project_id AND r.number=p.number))`, target.project, target.number).Scan(&visible); err != nil {
		return false, err
	}
	return visible, nil
}

// A successful head workflow may coexist with a missing check on the
// default branch. Name validate only when the target branch actually
// requires that exact check and App. Neither result gives merge credit.
func lifecycleCIReason(ctx context.Context, provider pullMergeProvider, o reviewprovider.CIObservation) (string, error) {
	const missing = "ci_required_check_missing"
	if o.State != "unproven" || o.Authority.State != "complete" || o.Authority.Branch == "" ||
		o.Authority.Branch == o.Target.BaseRef || o.Selection != "head" || o.SelectedCommitSHA != o.Target.HeadSHA ||
		o.Actions == nil || o.Actions.HeadSHA != o.Target.HeadSHA || IntegrationHeadCI(o.Actions.Runs) != "green" {
		return missing, nil
	}
	var validation reviewprovider.RequiredCIAssessmentCheck
	for _, check := range o.Assessment.Checks {
		if check.Context == "validate" && check.AppID == actionsAppID && check.State == "satisfied" {
			validation = check
		}
	}
	passed, validate := false, false
	for _, run := range latestHeadRuns(o.Actions.Runs) {
		if run.HeadSHA != o.Target.HeadSHA || run.Event != "pull_request" || run.Conclusion != "success" {
			continue
		}
		passed = true
		if validation.RunID == run.ID && validation.RunAttempt == run.RunAttempt && validation.CheckRunID > 0 {
			validate = true
		}
	}
	if !passed {
		return missing, nil
	}
	moved := o.Candidate != nil && reviewprovider.NonstrictHeadCICandidate(*o.Candidate, o.Target, o.Authority)
	reason := "ci_head_passed_gate_missing"
	if moved {
		reason = "ci_head_passed_base_moved"
	}
	if !validate || provider == nil || !successfulValidation(o, validation.CheckRunID) {
		return reason, nil
	}
	// Only a rules lookup, never another workflow scan. Keep it inside
	// the observation budget and preserve the head facts if it fails.
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	base, err := provider.RequiredCheckAuthority(ctx, o.Target.Repository, o.Target.BaseRef)
	if err != nil || base.State != "complete" || base.Reason != "" || !strings.EqualFold(base.Repository, o.Target.Repository) ||
		base.Branch != o.Target.BaseRef || len(base.Checks) != 1 || base.Checks[0] != (reviewprovider.RequiredCheck{Context: "validate", AppID: actionsAppID}) {
		return reason, err
	}
	if moved {
		return "ci_validate_passed_base_moved", nil
	}
	return "ci_validate_passed_gate_missing", nil
}

// Skipped and neutral checks can satisfy GitHub's rules. Only a
// successful check justifies saying that validate passed.
func successfulValidation(o reviewprovider.CIObservation, id int64) bool {
	if o.Results != nil {
		for _, check := range o.Results.Checks {
			if check.ID == id && check.HeadSHA == o.Target.HeadSHA && check.Name == "validate" && check.AppID == actionsAppID {
				return check.Status == "completed" && check.Conclusion == "success"
			}
		}
	}
	return false
}

func observeLifecycleCIGateWithCohort(ctx context.Context, reader TargetReader, plan SourcePlan, cohort *reviewprovider.CIGateCohort) (reviewprovider.CIObservation, string, error) {
	var observation reviewprovider.CIObservation
	gate := plan.Repository.DefaultBranch
	if gate == "" || !safeText(gate, 256) {
		return observation, "ci_gate_unproven", nil
	}
	source := sourcePlanObservation(plan)
	var err error
	if cohort != nil {
		observation, err = cohort.ObserveCIGate(ctx, sourceCITarget(source), gate)
	} else if gateReader, ok := advertisedCIGateReader(reader); ok {
		observation, err = gateReader.ObserveCIGate(ctx, sourceCITarget(source), gate)
	} else if baseReader, ok := reader.(sourceCIReader); ok && gate == source.BaseRef {
		// Older adapters are safe only when selected and actual gates coincide.
		observation, err = baseReader.ObserveRequiredCI(ctx, sourceCITarget(source))
	} else {
		return observation, "ci_gate_reader_unavailable", nil
	}
	if err != nil {
		return reviewprovider.CIObservation{}, "", err
	}
	if !validCIWithAuthorityBranch(observation, source, gate, false) || observation.StartedAt.Before(mustLifecycleTime(source.ObservedAt)) || observation.ObservedAt.Before(observation.StartedAt) || observation.ObservedAt.After(time.Now().Add(5*time.Second)) {
		return reviewprovider.CIObservation{}, "ci_observation_unproven", nil
	}
	finalRepo, err := reader.Repository(ctx, plan.Repository.ID)
	if err != nil {
		return reviewprovider.CIObservation{}, "", err
	}
	if finalRepo.ID != plan.Repository.ID || finalRepo.FullName != plan.Repository.FullName || finalRepo.DefaultBranch != gate {
		return reviewprovider.CIObservation{}, "ci_gate_changed", nil
	}
	return observation, "", nil
}

// Use the final branch's required-check authority without replacing the actual
// PR comparison. A stacked result never claims a hypothetical final merge ran.
func observeLifecycleCIGate(ctx context.Context, reader TargetReader, plan SourcePlan) (reviewprovider.CIObservation, string, error) {
	return observeLifecycleCIGateWithCohort(ctx, reader, plan, nil)
}
