package reviewexec

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"

	"github.com/FireController-FireDevOps/FireController/internal/core"
)

// MergeGateProject pins the local configuration and policy used by a trusted
// daemon merge-gate pass. A zero policy revision denotes absent policy.
type MergeGateProject struct {
	ProjectID                             string
	RepositoryID                          int64
	Configuration                         Configuration
	ConfigurationRevision, PolicyRevision int64
}

// MergeGateState is what one full gate pass decided for a PR it judges.
type MergeGateState struct {
	Head, Base string
	Approved   bool
	// Refused says what is wrong with the PR; the gate won't pass until
	// somebody acts. Holding says what a pass still waits for.
	Refused, Holding string
}

// MergeGateProject reads the current local inventory without an agent identity
// or provider request. It is for trusted in-process use only.
func (e *Engine) MergeGateProject(ctx context.Context, projectID string) (MergeGateProject, error) {
	if ctx == nil || e == nil || e.store == nil || !identifier.MatchString(projectID) {
		return MergeGateProject{}, invalid()
	}
	var project MergeGateProject
	err := e.readAdmission(ctx, func(ctx context.Context, tx *sql.Tx) error {
		var err error
		project, _, err = readMergeGateProject(ctx, tx, projectID)
		return err
	})
	if err != nil {
		return MergeGateProject{}, err
	}
	return project, nil
}

func readMergeGateProject(ctx context.Context, tx *sql.Tx, projectID string) (MergeGateProject, Policy, error) {
	project := MergeGateProject{ProjectID: projectID}
	if err := tx.QueryRowContext(ctx, `SELECT github_repository_id FROM projects WHERE id=?`, projectID).Scan(&project.RepositoryID); err != nil {
		return MergeGateProject{}, Policy{}, err
	}
	var err error
	project.Configuration, project.ConfigurationRevision, err = readConfiguration(ctx, tx, projectID)
	if err != nil {
		return MergeGateProject{}, Policy{}, err
	}
	policy, err := readPolicy(ctx, tx, projectID)
	var failure *core.Error
	if errors.As(err, &failure) && failure.Code == "reviews_policy_unconfigured" {
		return project, Policy{}, nil
	}
	if err != nil {
		return MergeGateProject{}, Policy{}, err
	}
	project.PolicyRevision = policy.Revision
	return project, policy.Policy, nil
}

// MergeGateWake signals that a finding was routed or settled, or that review
// rounds or a review were added or changed, so the merge gate
// can look again now. Signals coalesce; the gate's regular pass is the fallback.
func (e *Engine) MergeGateWake() <-chan struct{} { return e.mergeGateWake }

// WakeMergeGate signals a committed review change outside this engine.
func (e *Engine) WakeMergeGate() { e.wakeMergeGate() }

// wakeMergeGate is called after the change commits.
func (e *Engine) wakeMergeGate() {
	select {
	case e.mergeGateWake <- struct{}{}:
	default:
	}
}

// mutateReview runs a write that can change a PR's review hold, then signals
// the merge gate once it has committed.
func (e *Engine) mutateReview(ctx context.Context, scope core.Scope, mutation core.Mutation, change func(context.Context, *sql.Tx) (any, error)) (json.RawMessage, error) {
	result, err := e.store.Mutate(ctx, scope, mutation, change)
	if err == nil {
		e.wakeMergeGate()
	}
	return result, err
}

// MergeGateReviewReasons evaluates one queued PR's review lane state in a
// local snapshot. The caller selects the front PR and verifies its native CI.
func (e *Engine) MergeGateReviewReasons(ctx context.Context, project MergeGateProject, number int64) ([]string, error) {
	if ctx == nil || e == nil || e.store == nil || !identifier.MatchString(project.ProjectID) || number <= 0 || number > 2147483647 {
		return nil, invalid()
	}
	reasons := []string{}
	err := e.readAdmission(ctx, func(ctx context.Context, tx *sql.Tx) error {
		current, policy, err := readMergeGateProject(ctx, tx, project.ProjectID)
		if err != nil {
			return err
		}
		if current.RepositoryID != project.RepositoryID || current.ConfigurationRevision != project.ConfigurationRevision ||
			current.PolicyRevision != project.PolicyRevision || !slices.Contains(current.Configuration.Queue, number) {
			reasons = []string{"review_configuration_changed"}
			return nil
		}
		reasons, err = e.mergeGateReasons(ctx, tx, current, policy, number)
		return err
	})
	if err != nil {
		return nil, err
	}
	return reasons, nil
}

// mergeGateReasons is the review half of the gate's decision for one queued
// PR, against the project's current configuration and policy.
func (e *Engine) mergeGateReasons(ctx context.Context, tx *sql.Tx, current MergeGateProject, policy Policy, number int64) ([]string, error) {
	capability := e.capabilities[current.Configuration.CapabilityID]
	if current.PolicyRevision == 0 || !validPolicy(policy) || capability.Provider != "coderabbit" || e.validateConfiguration(current.Configuration) != nil {
		return []string{"review_policy_unconfigured"}, nil
	}
	for _, channel := range policy.RequiredChannels {
		if !slices.Contains(current.Configuration.Channels, channel) {
			return []string{"review_policy_unconfigured"}, nil
		}
	}
	reason, err := mergeGatePullReviewReason(ctx, tx, current, policy, number)
	if err != nil {
		return nil, err
	}
	reasons := []string{}
	if reason != "" {
		reasons = append(reasons, reason)
	}
	return reasons, nil
}

func mergeGatePullReviewReason(ctx context.Context, tx *sql.Tx, project MergeGateProject, policy Policy, number int64) (string, error) {
	projectID := project.ProjectID
	obligations, err := sourceObligationCount(ctx, tx, projectID, number)
	if err != nil {
		return "", err
	}
	if obligations > 0 {
		return "source_obligations_pending", nil
	}
	// Only work routed to this PR holds it. A route out of this PR, including
	// an unassigned one, has left it (as in combined readiness).
	incoming, capacity, err := incomingRoutePolicyFacts(ctx, tx, projectID, number)
	if err != nil {
		return "", err
	}
	if incoming > 0 || capacity {
		return "routed_findings_pending", nil
	}
	var active bool
	err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM review_operations o
WHERE o.project_id=? AND o.pull_number=? AND (o.state IN ('queued','preparing','posting','active','uncertain')
OR (o.state='held' AND EXISTS(SELECT 1 FROM review_execution_reservations r WHERE r.attempt_id=o.attempt_id))))`, projectID, number).Scan(&active)
	if err != nil {
		return "", err
	}
	if active {
		return "review_operation_pending", nil
	}
	// A review started for this PR by number can wait for a free slot before it
	// becomes an operation. One that names no PR may pick another, so it holds none.
	err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM review_selections WHERE project_id=? AND expected_pull_number=? AND state IN ('queued','selecting'))`, projectID, number).Scan(&active)
	if err != nil {
		return "", err
	}
	if active {
		return "review_operation_pending", nil
	}
	if count, err := subagentPending(ctx, tx, projectID, number); err != nil {
		return "", err
	} else if count > 0 {
		return "review_evidence_pending", nil
	}
	// Closing a lane does not settle a CLI review that stopped early but saved findings. It has no
	// completed-round proof, so closing its lane would otherwise hide them.
	if err := tx.QueryRowContext(ctx, undecidedPartialCLI, projectID, number).Scan(&active); err != nil {
		return "", err
	} else if active {
		return "review_evidence_pending", nil
	}
	// Nor does it settle a Hosted review someone else asked for.
	if pending, err := selectionExternalHostedPending(ctx, tx, projectID, project.RepositoryID, number); err != nil {
		return "", err
	} else if pending {
		return "review_evidence_pending", nil
	}
	for _, channel := range []string{"cli", "hosted"} {
		state, err := channelProgress(ctx, tx, projectID, project.RepositoryID, number, channel)
		if err != nil {
			return "", err
		}
		if state.Pending {
			return "review_evidence_pending", nil
		}
		if !slices.Contains(policy.RequiredChannels, channel) {
			continue
		}
		if state.RoundsConfigured && state.RoundsComplete || !state.RoundsConfigured && state.Covered {
			continue
		}
		return "review_rounds_pending", nil
	}
	return "", nil
}

// MergeGateCIPassed reports whether a coordinator vouched for this head's CI.
// No route records such a pass yet, so unreadable CI always holds the PR.
func (e *Engine) MergeGateCIPassed(context.Context, string, int64, string) (bool, error) {
	return false, nil
}

// MergeGateCIFailed ends a coordinator's pass once the head's CI was read as
// failed. There is none to end until passes can be recorded.
func (e *Engine) MergeGateCIFailed(context.Context, string, int64, string) error { return nil }
