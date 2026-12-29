package client

import (
	"strings"
	"testing"
)

func TestGenericHostedAllowanceDiagnosticReportsOnlyRetainedCause(t *testing.T) {
	const reason = "hosted_allowance_unproven"
	diagnostic := hostedAllowanceFailureDiagnostic("hosted", "held", reason)
	if diagnostic == nil || !strings.Contains(diagnostic.Explanation, "the detailed cause was not retained") || !strings.Contains(diagnostic.NextAction, "No retry deadline was established") {
		t.Fatalf("missing generic retained diagnostic: %+v", diagnostic)
	}
	for _, other := range []struct{ channel, state, reason string }{
		{"cli", "held", reason},
		{"hosted", "active", reason},
		{"hosted", "held", "unknown_reason"},
	} {
		if got := hostedAllowanceFailureDiagnostic(other.channel, other.state, other.reason); got != nil {
			t.Fatalf("unexpected allowance diagnostic for %+v: %+v", other, got)
		}
	}
	compact := AgentReviewOperationStatus(ReviewOperationStatus{Channel: "hosted", State: "held", Reason: reason})
	full := AgentReviewOperation(ReviewOperation{Channel: "hosted", State: "held", Reason: reason})
	if compact.Diagnostic == nil || full.Diagnostic == nil || compact.Diagnostic.Explanation != diagnostic.Explanation || full.Diagnostic.Explanation != diagnostic.Explanation {
		t.Fatal("rendered operation views did not retain the generic allowance explanation")
	}
	if !strings.Contains(compact.Diagnostic.NextAction, "diagnostics:true") || !strings.Contains(full.Diagnostic.NextAction, "No original query handle") {
		t.Fatal("rendered operation views lost their original query recovery guidance")
	}
}
