package mcpadapter

import (
	"testing"
)

func TestMCPSchedulingLocalContract(t *testing.T) {

	const input = `{"pull_number":7,"expected_revision":0,"paused":false,"idempotency_key":"first"}`
	a, err := reviewSchedulingArguments("review_pull_scheduling_update", []byte(input))
	if err != nil || a.key != "first" {
		t.Fatal(a, err)
	}
	for _, name := range []string{"review_pull_scheduling_read", "review_lane_diagnostic", "review_scheduling_read"} {
		if _, err := reviewSchedulingArguments(name, []byte(input)); err == nil {
			t.Fatal("read accepted write fields", name)
		}
	}

}
