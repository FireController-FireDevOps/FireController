package mcpadapter

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/client"
	"github.com/google/jsonschema-go/jsonschema"
)

func TestPreparedReviewQueuePriorityKeySchemaMatchesParser(t *testing.T) {
	for _, def := range queuePriorityDefinitions() {
		if def.name != queuePrioritySet {
			continue
		}
		encoded, err := json.Marshal(def.schema)
		if err != nil {
			t.Fatal(err)
		}
		var schema jsonschema.Schema
		if err = json.Unmarshal(encoded, &schema); err != nil {
			t.Fatal(err)
		}
		rule, err := schema.Resolve(nil)
		if err != nil {
			t.Fatal(err)
		}
		for _, tc := range []struct {
			key   string
			valid bool
		}{
			{"key", true}, {"!", true}, {"~", true}, {"with spaces", true}, {"--literal=value", true},
			{strings.Repeat("x", 128), true}, {strings.Repeat("x", 129), false},
			{"", false}, {" ", false}, {" key", false}, {"key ", false}, {"pr-é", false},
			{"key\n", false}, {"interior\ttab", false}, {"key\x7f", false}, {"key\x00", false},
		} {
			t.Run(tc.key, func(t *testing.T) {
				raw, err := json.Marshal(map[string]any{"pull_numbers": []int{7, 3}, "expected_revision": 0, "priority": false, "idempotency_key": tc.key})
				if err != nil {
					t.Fatal(err)
				}
				var wire any
				if err = json.Unmarshal(raw, &wire); err != nil {
					t.Fatal(err)
				}
				args, parsed := queuePriorityArguments(def.name, raw)
				if schemaErr := rule.Validate(wire); (schemaErr == nil) != tc.valid || (parsed == nil) != tc.valid || client.ValidMutationKey(tc.key) != tc.valid || tc.valid && args.key != tc.key {
					t.Fatalf("schema=%v parser=%v key=%q", schemaErr, parsed, args.key)
				}
			})
		}
		return
	}
	t.Fatal("queue priority update definition missing")
}
