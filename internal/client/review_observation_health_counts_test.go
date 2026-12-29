package client

import (
	"encoding/json"
	"testing"
)

func TestPullObservationHealthCountsAreNonnegative(t *testing.T) {
	for _, tc := range []struct {
		name  string
		body  string
		valid bool
	}{
		{"omitted", `{"state":"waiting"}`, true},
		{"zero", `{"state":"waiting","ci_required_checks":0,"ci_failed_checks":0}`, true},
		{"negative required", `{"state":"waiting","ci_required_checks":-1}`, false},
		{"negative failed", `{"state":"waiting","ci_failed_checks":-1}`, false},
		{"positive independent counts", `{"state":"waiting","ci_required_checks":1,"ci_failed_checks":2}`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var observation ReviewPullObservationHealth
			if err := json.Unmarshal([]byte(tc.body), &observation); err != nil {
				t.Fatal(err)
			}
			if validPullObservationHealth(&observation) != tc.valid {
				t.Fatalf("unexpected count validity: want %v", tc.valid)
			}
		})
	}
}
