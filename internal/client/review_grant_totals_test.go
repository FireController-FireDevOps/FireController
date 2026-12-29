package client

import (
	"math"
	"testing"
)

func TestReviewGrantTotalsRequireBoundedCountsOnlyOnGrant(t *testing.T) {
	low, high := int64(1), int64(3)
	grant := ConfigureReviewRoundControlRequest{Action: "grant", Minimum: &low, Maximum: &high}
	receipt := ReviewRoundControlReceipt{Completed: 4, Pending: 2, MinimumTotal: 7, MaximumTotal: 9}
	if !validGrantTotals(receipt, grant) || !validGrantTotals(ReviewRoundControlReceipt{}, grant) {
		t.Fatal("valid or legacy receipt refused")
	}
	for _, action := range []string{"close", "taper"} {
		if validGrantTotals(receipt, ConfigureReviewRoundControlRequest{Action: action}) {
			t.Fatal("accepted grant totals on", action)
		}
	}
	for _, bad := range []ReviewRoundControlReceipt{{Pending: 1}, {Pending: -1, Completed: 5, MinimumTotal: 5, MaximumTotal: 7}, {Completed: 4, Pending: 2, MinimumTotal: 7, MaximumTotal: 8}, {Completed: math.MaxInt64, Pending: 1, MinimumTotal: math.MinInt64 + 1, MaximumTotal: math.MinInt64 + 3}} {
		if validGrantTotals(bad, grant) {
			t.Fatal("accepted inconsistent totals", bad)
		}
	}
	low = 0
	receipt.MinimumTotal = 4
	if !validGrantTotals(receipt, grant) {
		t.Fatal("zero minimum required extra completions")
	}
}

func TestReviewRetainedTaperDoesNotClaimNewStreak(t *testing.T) {
	r := ReviewRoundControl{Configured: true, InitiallyTapered: true, Tapered: true, Dry: 1, Taper: 3, Closed: true}
	view := AgentReviewRounds(r)
	if view.ReviewRoundControl != r || view.State != RoundStateRetainedTaper || view.StateDetail == "" {
		t.Fatal(r)
	}
}
