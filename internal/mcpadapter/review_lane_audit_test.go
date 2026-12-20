package mcpadapter

import (
	"encoding/json"
	"testing"
)

func TestReviewLaneDiagnosticAndDecisionHistoryMCP(t *testing.T) {
	valid := json.RawMessage(`{"channel":"cli","before":42,"limit":12}`)
	a, err := reviewLaneAuditArguments("review_selection_decision_history", valid)
	if err != nil || a.auditBefore != 42 || a.auditLimit != 12 {
		t.Fatal(a, err)
	}
	for _, data := range []string{`{"channel":"cli","before":1}`, `{"channel":"cli","limit":null}`, `{"channel":"any"}`, `{"channel":"cli","refresh":true}`} {
		if _, err := reviewLaneAuditArguments("review_lane_diagnostic", json.RawMessage(data)); err == nil {
			t.Fatal(data)
		}
	}
}
