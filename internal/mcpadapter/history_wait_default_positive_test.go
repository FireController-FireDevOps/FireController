package mcpadapter

import (
	"encoding/json"
	"testing"
)

func TestHistoryManagementDefaultWaitIsOnlyForEnqueue(t *testing.T) {
	cases := []struct {
		name, body string
		wait       int
	}{
		{"history_collection_enqueue", `{"pull_numbers":[47],"idempotency_key":"one"}`, 2},
		{"history_collection_enqueue", `{"pull_numbers":[47],"idempotency_key":"one","wait_seconds":0}`, 0},
		{"history_collection_read", `{"collection_id":"history_collection_0123456789abcdef0123456789abcdef"}`, 0},
	}
	for _, tc := range cases {
		got, err := parseExistingManagementArguments(tc.name, json.RawMessage(tc.body))
		if err != nil || got.input.WaitSeconds != tc.wait {
			t.Errorf("%s wait = %+v, %v; want %d", tc.name, got, err, tc.wait)
		}
	}
}
