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

func TestDiagnosticForReviewQueueAdd(t *testing.T) {
	for _, def := range queueChangeDefinitions() {
		if def.name != "review_queue_add" {
			continue
		}
		raw := json.RawMessage(`{"expected_configuration_revision":2,"pull_number":4,"idempotency_key":"k","rounds":{"cli":{"maximum":"PRIVATE"}}}`)
		_, err := parseArguments(def.name, raw)
		d, ok := explainInvalidArguments(err, def.schema, raw).(*Diagnostic)
		if !ok || d.Details == nil {
			t.Fatal("missing field", d)
		}
		details, ok := d.Details.(map[string]any)
		if !ok || details["field"] != "rounds.cli.maximum" {
			t.Fatal(d)
		}
		return
	}
	t.Fatal("missing tool")
}
