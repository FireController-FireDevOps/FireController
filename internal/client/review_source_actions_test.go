package client

import (
	"strings"
	"testing"
)

func TestParentMovedActionChecksBaseRepairSetting(t *testing.T) {
	action := sourceHoldAction("held", "parent_moved")
	check := strings.Index(action, "settings.review.base_repair")
	if check < 0 || !strings.Contains(action, "hold mode, automatic repair is disabled") ||
		!strings.Contains(action, "on mode") || strings.Index(action, "gh pr edit") <= check ||
		!strings.Contains(action, "automatic base repair is not implemented even in on mode") ||
		!strings.Contains(action, "changing the setting cannot resolve this hold") ||
		!strings.Contains(action, "an authorized owner can reapply the same base once") ||
		!strings.Contains(action, "project’s authorization and active-review rules") ||
		!strings.Contains(action, "new key") || !strings.Contains(action, "A refresh does not authorize a push") ||
		strings.Contains(action, "repair did not take") {
		t.Fatal(action)
	}
	if got := sourceHoldAction("completed", "parent_moved"); got != "" {
		t.Fatal(got)
	}
}

func TestSourceActionOnlyDescribesTheRetainedHold(t *testing.T) {
	v := ReviewSourceOperation{State: "held", Reason: "parent_moved"}
	direct := AgentReviewSourceOperation(v)
	terminal, ok := AgentReviewSourceResult(ReviewSourceResult{Operation: &v}).(ReviewSourceOperationOutput)
	if !ok || direct.Action == "" || terminal.Action != direct.Action || direct.Action != sourceHoldAction(v.State, v.Reason) {
		t.Fatal("missing source guidance")
	}
	v.State = "completed"
	if AgentReviewSourceOperation(v).Action != "" {
		t.Fatal("advised repair after completion")
	}
}
