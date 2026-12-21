package cli

import "testing"

func TestReviewLaneDiagnosticAndDecisionHistoryCLI(t *testing.T) {
	call, ok := parseInvocation([]string{"reviews", "decision-history", "--channel", "hosted", "--before", "24", "--limit", "20"})
	if !ok || call.laneAudit.Before != 24 || call.laneAudit.Limit != 20 || call.mutation != nil {
		t.Fatal(call, ok)
	}
	for _, args := range [][]string{{"lane-diagnostic", "--channel", "cli", "--limit", "3"}, {"decision-history", "--channel", "hosted", "--before", "00"}, {"decision-history", "--channel", "cli", "--limit", "101"}} {
		if _, ok := parseInvocation(append([]string{"reviews"}, args...)); ok {
			t.Fatal(args)
		}
	}
}
