package reviewexec

import (
	"context"
	"database/sql"
	"testing"
)

func TestPreparationPreservesIncomingRouteHoldReason(t *testing.T) {
	f, source, sourceID := routeFixture(t, 1)
	adjudicationComplete(t, f, source)

	admin := f.scope(t, attemptProject, f.admin, true)
	current, err := f.e.ReadPolicy(t.Context(), admin)
	if err != nil {
		t.Fatal(err)
	}
	input := policyInput(current.Revision)
	hold := true
	input.BlockReviewsOnIncomingFindings = &hold
	policyConfigure(t, f, admin, "preparation-route-hold-policy", input)

	routeCreate(t, f, sourceID, "preparation-route-hold", routeRequest(0, 0, 4))
	err = f.e.readAdmission(t.Context(), func(ctx context.Context, tx *sql.Tx) error {
		policy, err := readPolicy(ctx, tx, attemptProject)
		if err != nil {
			return err
		}
		refusal := checkIncomingRoutesForReview(ctx, tx, attemptProject, 4, policy.Policy)
		if refusal == nil || preparationReason(refusal) != "routed_findings_pending" {
			t.Fatalf("configured incoming-route hold lost its reason: %v", refusal)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
