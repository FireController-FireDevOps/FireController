package mcpadapter

import (
	"encoding/json"
	"testing"
)

func TestAssignmentEventToolOptInsAndRecoveryArgs(t *testing.T) {
	for _, name := range []string{"inbox_events", "wait_for_messages"} {
		parse := func(raw string) (arguments, error) {
			if name == "wait_for_messages" {
				return messageWaitArguments(json.RawMessage(raw))
			}
			return parseArguments(name, json.RawMessage(raw))
		}
		v, err := parse(`{"cursor":"saved","include_assignments":true}`)
		if err != nil || !v.assignments {
			t.Fatal(name, v, err)
		}
		v, err = parse(`{"cursor":"saved"}`)
		if err != nil || v.assignments {
			t.Fatal(name, v, err)
		}
		for _, raw := range []string{`{"cursor":"saved","include_assignments":null}`, `{"cursor":"saved","include_assignments":"true"}`, `{"cursor":"saved","include_assignments":true,"include_assignments":false}`} {
			if _, err := parse(raw); err == nil {
				t.Fatal(name, raw)
			}
		}
	}
	v, err := parseArguments("inbox_snapshot", json.RawMessage(`{"assignment_after":"saved"}`))
	if err != nil || v.assignmentAfter != "saved" {
		t.Fatal(v, err)
	}
	for _, raw := range []string{`{"assignment_after":"saved","cursor":"page"}`, `{"assignment_after":""}`, `{"assignment_after":" invalid"}`, `{"assignment_after":null}`} {
		if _, err := parseArguments("inbox_snapshot", json.RawMessage(raw)); err == nil {
			t.Fatal(raw)
		}
	}
	if _, err := parseArguments("inbox_list", json.RawMessage(`{"assignment_after":"saved"}`)); err == nil {
		t.Fatal("list accepted recovery")
	}
}
