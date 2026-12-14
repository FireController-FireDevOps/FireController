package mcpadapter

import (
	"encoding/json"
	"math"
	"testing"
)

func TestProjectMapToolExpectedRevisionsUseExactSchemaIntegers(t *testing.T) {
	for _, tool := range []struct {
		name   string
		fields string
		zero   bool
	}{
		{"map_entry_update", `"entry_id":"entry","changes":{"state":"Ready"}`, false},
		{"map_entry_replace", `"entry_id":"entry","entry":{"kind":"section","title":"Queue"}`, false},
		{"job_workstream_replace", `"job_id":"job","workstream_id":""`, true},
	} {
		t.Run(tool.name, func(t *testing.T) {
			parse := func(token string) (arguments, error) {
				return projectMapArguments(tool.name, json.RawMessage(`{"idempotency_key":"key","expected_revision":`+token+","+tool.fields+"}"))
			}
			for _, tc := range []struct {
				token string
				want  int64
			}{
				{"1", 1}, {"1.0", 1}, {"1e0", 1}, {"10e-1", 1},
				{"9007199254740993.0", 9007199254740993},
				{"9.223372036854775806e18", math.MaxInt64 - 1},
			} {
				if got, err := parse(tc.token); err != nil || got.projectMap.revision != tc.want {
					t.Fatalf("integral revision %s: got %+v, err=%v", tc.token, got.projectMap, err)
				}
			}
			if got, err := parse("0.0"); tool.zero != (err == nil) || tool.zero && got.projectMap.revision != 0 {
				t.Fatalf("zero revision should be valid=%t, got %+v, err=%v", tool.zero, got.projectMap, err)
			}
			for _, token := range []string{`"1"`, "1.5", "0.1", "-1", "9223372036854775807.0", "9223372036854775808"} {
				if _, err := parse(token); err == nil {
					t.Fatalf("invalid revision %s accepted", token)
				}
			}
		})
	}
}
