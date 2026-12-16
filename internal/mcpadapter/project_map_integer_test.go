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

func TestProjectMapReadUsesExactSchemaIntegers(t *testing.T) {
	for _, tc := range []struct {
		tool, input string
		revision    int64
		limit       int
	}{
		{"map_entry_revision_read", `{"entry_id":"entry","revision":9.223372036854775807e18}`, math.MaxInt64, 25},
		{"map_entry_revision_read", `{"entry_id":"entry","revision":1e18}`, 1000000000000000000, 25},
		{"map_entry_history", `{"entry_id":"entry","limit":1.5e1}`, 0, 15},
		{"map_entry_list", `{"limit":100.0}`, 0, 100},
		{"job_workstream_history", `{"job_id":"job","limit":0.5e1}`, 0, 5},
		{"job_workstream_history", `{"job_id":"job"}`, 0, 25},
	} {
		got, err := projectMapArguments(tc.tool, json.RawMessage(tc.input))
		if err != nil || got.projectMap.revision != tc.revision || got.projectMap.page.Limit != tc.limit {
			t.Fatalf("%s %s: got %+v, err=%v", tc.tool, tc.input, got.projectMap, err)
		}
	}
	for _, token := range []string{"1e19", "1e-19", "0e0"} {
		if _, err := projectMapArguments("map_entry_revision_read", json.RawMessage(`{"entry_id":"entry","revision":`+token+"}")); err == nil {
			t.Fatalf("out-of-range or fractional revision %s accepted", token)
		}
	}
	for _, token := range []string{"1.01e2", "0.5e-1", "0e0"} {
		if _, err := projectMapArguments("map_entry_list", json.RawMessage(`{"limit":`+token+"}")); err == nil {
			t.Fatalf("out-of-range or fractional page limit %s accepted", token)
		}
	}
}

func TestProjectMapPositionNormalizationPreservesLiteralProse(t *testing.T) {
	got, ok := canonicalizeMapPositionField(json.RawMessage(`{"description":"A < B & C > D","position":1.0}`))
	if !ok || string(got) != `{"description":"A < B & C > D","position":1}` {
		t.Fatalf("position normalization changed nearby prose encoding: %s", got)
	}
}
