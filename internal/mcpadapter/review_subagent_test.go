package mcpadapter

import (
	"testing"
)

func TestMCPSubagentLocalContract(t *testing.T) {
	const input = `{"idempotency_key":"first","pull_number":7,"head_sha":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","reviewer":"Sol","scope":"queue","duration_seconds":0,"findings":[]}`
	a, err := subagentArguments("review_subagent_record", []byte(input))
	if err != nil || a.key != "first" || a.subagentRecord.PullNumber != 7 || a.subagentRecord.Findings == nil {
		t.Fatal("request changed", err)
	}
	if _, err := subagentArguments("review_subagent_record", []byte(`{"idempotency_key":null,`+input[1:])); err == nil {
		t.Fatal("duplicate key accepted")
	}

}
