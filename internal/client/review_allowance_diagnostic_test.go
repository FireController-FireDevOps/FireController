package client

import (
	"reflect"
	"strings"
	"testing"
)

func TestHostedAllowanceFailureDiagnosticUsesOnlyRetainedOperation(t *testing.T) {
	reasons := []string{"hosted_allowance_history_invalid", "hosted_allowance_history_unavailable", "hosted_allowance_capture_invalid", "hosted_allowance_capture_unavailable", "hosted_allowance_query_post_unproven", "hosted_allowance_query_recording_pending", "hosted_allowance_capture_recording_pending"}
	for _, reason := range reasons {
		t.Run(reason, func(t *testing.T) {
			original := ReviewOperation{ID: "fixture-operation", Channel: "hosted", State: "held", Reason: reason, Revision: 4}
			full := AgentReviewOperation(original)
			compact := AgentReviewOperationStatus(ReviewOperationStatus{ID: original.ID, Channel: original.Channel, State: original.State, Reason: reason, Revision: original.Revision})
			if !reflect.DeepEqual(full.ReviewOperation, original) || full.Diagnostic == nil || !reflect.DeepEqual(full.Diagnostic, compact.Diagnostic) || !strings.Contains(full.Diagnostic.Explanation, "neither exhausted allowance") {
				t.Fatal(full, compact)
			}
			if hostedAllowanceFailureDiagnostic("cli", "held", reason) != nil || hostedAllowanceFailureDiagnostic("hosted", "active", reason) != nil {
				t.Fatal("guidance for unrelated lane or state")
			}
		})
	}
	if hostedAllowanceFailureDiagnostic("hosted", "held", "future_reason") == nil {
		return
	}
	t.Fatal("invented explanation for unknown reason")
}
