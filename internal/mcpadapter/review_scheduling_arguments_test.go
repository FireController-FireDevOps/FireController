package mcpadapter

import (
	"encoding/json"
	"testing"
)

func TestSchedulingPauseReasonIsOmittedOnResume(t *testing.T) {
	for _, raw := range []string{
		`{"pull_number":7,"expected_revision":2,"paused":false,"idempotency_key":"resume"}`,
		`{"pull_number":7,"expected_revision":2,"paused":true,"reason":"","idempotency_key":"pause-empty-reason"}`,
		`{"pull_number":7,"expected_revision":2,"paused":true,"reason":"Fixing","idempotency_key":"pause-reason"}`,
	} {
		if _, err := reviewSchedulingArguments("review_pull_scheduling_update", json.RawMessage(raw)); err != nil {
			t.Fatalf("rejected valid scheduling update %s: %v", raw, err)
		}
	}
	for _, raw := range []string{
		`{"pull_number":7,"expected_revision":2,"paused":false,"reason":"no longer allowed","idempotency_key":"resume-reason"}`,
		`{"pull_number":7,"expected_revision":2,"paused":false,"reason":"","idempotency_key":"resume-empty-reason"}`,
		`{"pull_number":7,"expected_revision":2,"paused":false,"reason":null,"idempotency_key":"resume-null-reason"}`,
	} {
		if _, err := reviewSchedulingArguments("review_pull_scheduling_update", json.RawMessage(raw)); err == nil {
			t.Fatalf("accepted reason on resume: %s", raw)
		}
	}
}
