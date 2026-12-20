package mcpadapter

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestCIWatchMainJobMCPStrictSelector(t *testing.T) {
	for _, test := range []struct {
		job  string
		want bool
	}{
		{`{"workflow_id":10,"name":"Exact Smoke","return_on_start":true}`, true},
		{`{"workflow_id":10,"name":"Exact Smoke","return_on_start":null}`, false},
		{`{"workflow_id":10,"name":"Exact Smoke","workflow_id":11}`, false},
		{`{"workflow_id":10,"name":"Exact Smoke","rerun":true}`, false},
		{`null`, false},
	} {
		raw := json.RawMessage(`{"targets":[{"pull_number":42,"head_sha":"` + strings.Repeat("a", 40) + `","main_job":` + test.job + `}]}`)
		in, err := ciWatchArguments(raw)
		if (err == nil) != test.want {
			t.Fatalf("wrong selector decision: %v (%s)", err, test.job)
		}
		if test.want && (in.ciWatchTargets[0].MainJob.WorkflowID != 10 || in.ciWatchTargets[0].MainJob.Name != "Exact Smoke" || !in.ciWatchTargets[0].MainJob.ReturnOnStart) {
			t.Fatal("selector changed during decoding")
		}
	}
}
