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
}
