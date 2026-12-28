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
		!strings.Contains(action, "new key") || strings.Contains(action, "repair did not take") {
		t.Fatal(action)
	}
	if got := sourceHoldAction("completed", "parent_moved"); got != "" {
		t.Fatal(got)
	}
}
