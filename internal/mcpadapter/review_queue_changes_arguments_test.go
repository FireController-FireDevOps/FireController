package mcpadapter

import (
	"encoding/json"
	"slices"
	"testing"
)

func TestExecutionQueueToolsKeepOrderingAndRequireReplayKey(t *testing.T) {
	for _, definition := range queueChangeDefinitions() {
		if !queueChangeTool(definition.name) {
			t.Fatalf("undispatched queue tool %s", definition.name)
		}
	}
	in := json.RawMessage(`{"expected_configuration_revision":3,"order":[42,17],"idempotency_key":"explicit"}`)
	got, err := parseArguments("review_queue_reorder", in)
	if err != nil || got.key != "explicit" || got.queueChange.ExpectedConfigurationRevision != 3 || !slices.Equal(got.queueChange.Order, []int64{42, 17}) {
		t.Fatalf("reorder lost its binding: %+v %v", got.queueChange, err)
	}
	for _, in := range []string{
		`{"expected_configuration_revision":3,"order":[42,17]}`,
		`{"expected_configuration_revision":3,"pull_number":42,"order":[42,17],"idempotency_key":"explicit"}`,
		`{"expected_configuration_revision":3,"order":[42,42],"idempotency_key":"explicit"}`,
	} {
		if _, err := parseArguments("review_queue_reorder", json.RawMessage(in)); err == nil {
			t.Fatalf("accepted invalid reorder: %s", in)
		}
	}
}
