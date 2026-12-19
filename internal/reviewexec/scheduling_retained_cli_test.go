package reviewexec

import (
	"encoding/json"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/strictjson"
)

func TestRetainedSchedulingCLIChoice(t *testing.T) {
	for _, tc := range []struct {
		name    string
		payload string
		enabled bool
		want    bool
	}{
		{"legacy-omission-off", `{}`, false, true},
		{"legacy-omission-on", `{}`, true, false},
		{"explicit-false-off", `{"automatic_cli": false }`, false, true},
		{"explicit-false-on", `{"automatic_cli": false}`, true, false},
		{"explicit-true-on", `{"automatic_cli": true}`, true, true},
		{"explicit-true-off", `{"automatic_cli": true}`, false, false},
		{"explicit-null-off", `{"automatic_cli": null }`, false, false},
		{"explicit-null-on", `{"automatic_cli": null}`, true, false},
		{"quoted-false", `{"automatic_cli": "false"}`, false, false},
		{"numeric-zero", `{"automatic_cli": 0}`, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var event struct {
				CLI json.RawMessage `json:"automatic_cli"`
			}
			if err := strictjson.Decode([]byte(tc.payload), &event); err != nil {
				t.Fatal(err)
			}
			if got := retainedSchedulingCLIMatches(event.CLI, tc.enabled); got != tc.want {
				t.Fatalf("retained scheduling CLI matches = %v, want %v", got, tc.want)
			}
		})
	}
}
