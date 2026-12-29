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

func TestDiagnosticForReviewPullSchedulingUpdate(t *testing.T) {
	for _, def := range reviewSchedulingDefinitions() {
		if def.name != "review_pull_scheduling_update" {
			continue
		}
		raw := json.RawMessage(`{"expected_revision":2,"pull_number":4,"idempotency_key":"k","paused":"PRIVATE"}`)
		_, err := reviewSchedulingArguments(def.name, raw)
		d, ok := explainInvalidArguments(err, def.schema, raw).(*Diagnostic)
		if !ok || d.Details == nil {
			t.Fatal("missing field", d)
		}
		details, ok := d.Details.(map[string]any)
		if !ok || details["field"] != "paused" {
			t.Fatal(d)
		}
		return
	}
	t.Fatal("missing tool")
}
