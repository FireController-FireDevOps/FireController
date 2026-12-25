package reviewexec

import (
	"context"
	"database/sql"

	"github.com/FireController-FireDevOps/FireController/internal/core"
)

// Incoming routes are independent finding obligations, not review captures.
// Dirty indexed authority refuses the assessment rather than passing zero obligations.
func incomingRoutePolicyFacts(ctx context.Context, tx *sql.Tx, project string, pull int64) (int64, bool, error) {
	pending, err := pendingIncomingRoutes(ctx, tx, project, pull)
	return pending, false, err
}

// checkIncomingRoutesForReview applies the project's explicit receiving hold
// at the native request and admission boundaries.
func checkIncomingRoutesForReview(ctx context.Context, tx *sql.Tx, project string, pull int64, policy Policy) error {
	if policy.BlockReviewsOnIncomingFindings == nil || !*policy.BlockReviewsOnIncomingFindings {
		return nil
	}
	pending, err := pendingIncomingRoutes(ctx, tx, project, pull)
	if err != nil {
		return err
	}
	if pending > 0 {
		return &core.Error{Code: "review_held", Message: "Resolve incoming routed findings before requesting another review.", Status: 409, Details: map[string]string{"reason": "routed_findings_pending"}}
	}
	return nil
}
