package reviewexec

import (
	"context"
	"database/sql"

	"github.com/FireController-FireDevOps/FireController/internal/core"
)

// Valid open routes only stop a review start when the project's policy opts
// into that hold. Routes that cannot be read hold only the merge.
func checkIncomingRoutesForReview(ctx context.Context, tx *sql.Tx, project string, pull int64, policy Policy) error {
	return checkIncomingRoutesForExecution(ctx, tx, project, pull, policy, false)
}

// Negative allowance retention cannot authorize another review, so the hold
// is irrelevant to storing an observation already made by this attempt.
func checkIncomingRoutesForExecution(ctx context.Context, tx *sql.Tx, project string, pull int64, policy Policy, retainCooldown bool) error {
	pending, err := readableIncomingRoutes(ctx, tx, project, pull)
	if err != nil {
		return err
	}
	if policy.BlockReviewsOnIncomingFindings && pending > 0 && !retainCooldown {
		return &core.Error{Code: "review_held", Message: "Resolve incoming routed findings before requesting another review.", Status: 409, Details: map[string]string{"reason": "routed_findings_pending"}}
	}
	return nil
}

// Incoming routes are independent finding obligations, not review captures.
// Dirty receiving-scope authority refuses the assessment rather than passing
// zero obligations. The boolean preserves the policy response shape.
func incomingRoutePolicyFacts(ctx context.Context, tx *sql.Tx, project string, pull int64) (int64, bool, error) {
	pending, err := pendingIncomingRoutes(ctx, tx, project, pull)
	if err != nil {
		found, err := checkedFindings(ctx, tx, project, pull, err)
		return found.routes, false, err
	}
	return pending, false, nil
}

// readableIncomingRoutes is for starting reviews: damage counts as none.
func readableIncomingRoutes(ctx context.Context, tx *sql.Tx, project string, pull int64) (int64, error) {
	pending, err := pendingIncomingRoutes(ctx, tx, project, pull)
	if lost, err := damagedRecord(ctx, err); err != nil || lost {
		return 0, err
	}
	return pending, nil
}

// An unassigned route is not a review-admission hold, but must never disappear
// from combined readiness or imply owner approval to merge.
func pendingUnassignedSourceRoutes(ctx context.Context, tx *sql.Tx, project string, pull int64) (int64, error) {
	var dirty bool
	if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM review_route_policy_invalidations WHERE project_id=? AND target_pull_number=0)", project).Scan(&dirty); err != nil {
		return 0, err
	}
	if dirty {
		return 0, routeStorageError()
	}
	var count int64
	err := tx.QueryRowContext(ctx, "SELECT count(*) FROM review_route_policy_facts f JOIN review_finding_routes r ON r.id=f.route_id AND r.project_id=f.project_id WHERE f.project_id=? AND r.source_pull_number=? AND f.target_pull_number=0 AND f.active=1 AND f.pending=1", project, pull).Scan(&count)
	if err != nil {
		return 0, err
	}
	entries, err := pendingRouteEntries(ctx, tx, project, pull, true)
	return count + entries, err
}
