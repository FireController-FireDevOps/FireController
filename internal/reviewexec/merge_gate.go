package reviewexec

import (
	"context"
	"database/sql"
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

// MergeGateReviewReasons evaluates PR review lane completion and pending work
// in one bounded local snapshot. The caller owns group membership and
// freshness of provider source observations.
func (e *Engine) MergeGateReviewReasons(ctx context.Context, project MergeGateProject, plans []SourcePlan) ([]string, error) {
	if ctx == nil || e == nil || e.store == nil || !identifier.MatchString(project.ProjectID) || len(plans) == 0 || len(plans) > 100 {
		return nil, invalid()
	}
	reasons := []string{}
	err := e.readAdmission(ctx, func(ctx context.Context, tx *sql.Tx) error {
		current, policy, err := readMergeGateProject(ctx, tx, project.ProjectID)
		if err != nil {
			return err
		}
		if current.RepositoryID != project.RepositoryID || current.ConfigurationRevision != project.ConfigurationRevision || current.PolicyRevision != project.PolicyRevision {
			reasons = []string{"review_configuration_changed"}
			return nil
		}
		capability := e.capabilities[current.Configuration.CapabilityID]
		if current.PolicyRevision == 0 || !validPolicy(policy) || capability.Provider != "coderabbit" || e.validateConfiguration(current.Configuration) != nil {
			reasons = []string{"review_policy_unconfigured"}
			return nil
		}
		for _, channel := range policy.RequiredChannels {
			if !slices.Contains(current.Configuration.Channels, channel) {
				reasons = []string{"review_policy_unconfigured"}
				return nil
			}
		}
		seen := make(map[int64]bool, len(plans))
		for _, plan := range plans {
			number := plan.Pull.Number
			if seen[number] || !slices.Contains(current.Configuration.Queue, number) || plan.Repository != plans[0].Repository || plan.Repository.ID != current.RepositoryID || !validCoverageSource(plan) || plan.Pull.IsDraft == nil || *plan.Pull.IsDraft {
				reasons = []string{"review_comparison_unproven"}
				return nil
			}
			seen[number] = true
			reason, err := mergeGatePullReviewReason(ctx, tx, current, policy, number)
			if err != nil {
				return err
			}
			if reason != "" && !slices.Contains(reasons, reason) {
				reasons = append(reasons, reason)
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return reasons, nil
}

func mergeGatePullReviewReason(ctx context.Context, tx *sql.Tx, project MergeGateProject, policy Policy, number int64) (string, error) {
	projectID := project.ProjectID
	if err := requireSourceObligationsClear(ctx, tx, projectID, number); err != nil {
		var failure *core.Error
		if errors.As(err, &failure) && failure.Code == "review_held" {
			if details, ok := failure.Details.(map[string]string); ok && details["reason"] == "source_obligations_pending" {
				return "source_obligations_pending", nil
			}
		}
		return "", err
	}
	unassigned, err := pendingUnassignedSourceRoutes(ctx, tx, projectID, number)
	if err != nil {
		return "", err
	}
	incoming, capacity, err := incomingRoutePolicyFacts(ctx, tx, projectID, number)
	if err != nil {
		return "", err
	}
	if unassigned > 0 || incoming > 0 || capacity {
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
