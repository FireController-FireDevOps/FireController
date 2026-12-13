package mcpadapter

import (
	"encoding/json"
	"testing"
)

func TestQueueAddArgumentsRejectNullRoundValues(t *testing.T) {
	for _, tc := range []struct {
		rounds string
		valid  bool
	}{
		{`null`, false},
		{`{"cli":null}`, false},
		{`{"cli":{"maximum":null,"taper":5}}`, false},
		{`{"cli":{"closed":null,"maximum":3}}`, false},
		{`{"cli":{"taper":5}}`, true},
		{`{"cli":{"maximum":3,"closed":false}}`, true},
	} {
		t.Run(tc.rounds, func(t *testing.T) {
			raw := json.RawMessage(`{"expected_configuration_revision":1,"pull_number":2,"idempotency_key":"fixture-key","rounds":` + tc.rounds + `}`)
			_, err := queueChangeArguments("review_queue_add", raw)
			if (err == nil) != tc.valid {
				t.Fatalf("valid=%v, error=%v", tc.valid, err)
			}
		})
	}
}
