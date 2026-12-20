package mcpadapter

import (
	"encoding/json"
	"testing"
)

func TestReviewReadArgumentsAcceptEquivalentSchemaIntegers(t *testing.T) {
	for _, n := range []string{"24", "24.0", "2.4e1"} {
		t.Run(n, func(t *testing.T) {
			activity, err := reviewActivityArguments(json.RawMessage(`{"hours":` + n + `,"pull_number":` + n + `,"timezone":"UTC"}`))
			if err != nil || activity.reviewActivity.Hours != 24 || activity.reviewActivity.PullNumber != 24 || activity.reviewActivity.Timezone != "UTC" {
				t.Fatalf("activity = %+v, %v", activity.reviewActivity, err)
			}
			audit, err := reviewLaneAuditArguments("review_selection_decision_history", json.RawMessage(`{"channel":"cli","before":`+n+`,"limit":`+n+`}`))
			if err != nil || audit.auditChannel != "cli" || audit.auditBefore != 24 || audit.auditLimit != 24 {
				t.Fatalf("audit = %q %d %d, %v", audit.auditChannel, audit.auditBefore, audit.auditLimit, err)
			}
		})
	}
	for _, raw := range []string{`{"hours":24.5}`, `{"hours":null}`, `{"hours":"24"}`, `{"hours":169.0}`, `{"hours":24,"hours":24.0}`, `{"hours":24,"extra":true}`} {
		if _, err := reviewActivityArguments(json.RawMessage(raw)); err == nil {
			t.Errorf("accepted invalid activity arguments: %s", raw)
		}
	}
	for _, raw := range []string{`{"channel":"cli","before":9223372036854775808}`, `{"channel":"cli","before":24.5}`, `{"channel":"cli","limit":null}`, `{"channel":"cli","limit":101.0}`, `{"channel":"cli","extra":1}`} {
		if _, err := reviewLaneAuditArguments("review_selection_decision_history", json.RawMessage(raw)); err == nil {
			t.Errorf("accepted invalid audit arguments: %s", raw)
		}
	}
	if _, err := reviewLaneAuditArguments("review_lane_diagnostic", json.RawMessage(`{"channel":"cli","before":24.0}`)); err == nil {
		t.Fatal("lane diagnostic accepted history-only paging argument")
	}
}
