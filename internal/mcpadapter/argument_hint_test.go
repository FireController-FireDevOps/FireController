package mcpadapter

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestArgumentDiagnosticUsesOnlyDeclaredFields(t *testing.T) {
	schema := map[string]any{"type": "object", "properties": map[string]any{"project": map[string]any{"type": "string"}, "limit": map[string]any{"type": "integer", "minimum": 1, "maximum": 30}}, "required": []string{"project", "limit"}, "additionalProperties": false}
	for _, tc := range []struct{ raw, want string }{
		{`{"limit":"PRIVATE"}`, "limit must be an integer from 1 through 30"},
		{`{}`, "limit is required"},
		{`{"limit":2,"PRIVATE":"PRIVATE"}`, "undeclared"},
		{`{"limit":2,"/properties/PRIVATE":"PRIVATE"}`, "undeclared"},
	} {
		err := explainInvalidArguments(invalidArguments(), schema, json.RawMessage(tc.raw))
		d := err.(*Diagnostic)
		body, _ := json.Marshal(d)
		if strings.Contains(string(body), "PRIVATE") || !strings.Contains(d.Message, tc.want) {
			t.Fatal(d)
		}
	}
	original := invalidArguments()
	for _, raw := range []string{`{"limit":1}`, `{`, strings.Repeat(" ", 256<<10) + "{}"} {
		if explainInvalidArguments(original, schema, json.RawMessage(raw)) != original {
			t.Fatal("changed unrelated input error")
		}
	}
	if len(schema["required"].([]string)) != 2 || len(schema["properties"].(map[string]any)) != 2 {
		t.Fatal("changed shared schema")
	}
}

func TestArgumentDiagnosticNamesAllMissingRequiredFields(t *testing.T) {
	schema := map[string]any{"type": "object", "properties": map[string]any{
		"first":  map[string]any{"type": "integer"},
		"second": map[string]any{"type": "integer"},
	}, "required": []string{"first", "second"}}
	for _, tc := range []struct{ raw, want string }{
		{`{}`, "first, second are required."},
		{`{"first":1}`, "second is required."},
	} {
		d := explainInvalidArguments(invalidArguments(), schema, json.RawMessage(tc.raw)).(*Diagnostic)
		if d.Message != tc.want {
			t.Fatalf("got %q want %q", d.Message, tc.want)
		}
	}
	original := invalidArguments()
	if explainInvalidArguments(original, schema, json.RawMessage(`{"first":1,"second":2}`)) != original {
		t.Fatal("changed a schema-accepted argument error")
	}
}

func TestArgumentDiagnosticDescribesStringLengths(t *testing.T) {
	for _, tc := range []struct {
		name, raw, want string
		property        map[string]any
	}{
		{"range short", `{"label":"a"}`, "label must be a string, from 2 through 5 characters long.", map[string]any{"type": "string", "minLength": 2, "maxLength": 5}},
		{"range long", `{"label":"abcdef"}`, "label must be a string, from 2 through 5 characters long.", map[string]any{"type": "string", "minLength": 2, "maxLength": 5}},
		{"minimum only", `{"label":"a"}`, "label must be a string, at least 2 characters long.", map[string]any{"type": "string", "minLength": 2}},
		{"maximum only", `{"label":"abcdef"}`, "label must be a string, at most 5 characters long.", map[string]any{"type": "string", "maxLength": 5}},
		{"exact length", `{"label":"a"}`, "label must be a string, exactly 2 characters long.", map[string]any{"type": "string", "minLength": 2, "maxLength": 2}},
		{"no length bounds", `{"label":1}`, "label must be a string.", map[string]any{"type": "string"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			schema := map[string]any{"type": "object", "properties": map[string]any{"label": tc.property}}
			d := explainInvalidArguments(invalidArguments(), schema, json.RawMessage(tc.raw)).(*Diagnostic)
			if d.Message != tc.want {
				t.Fatalf("got %q want %q", d.Message, tc.want)
			}
			original := invalidArguments()
			if explainInvalidArguments(original, schema, json.RawMessage(`{"label":"ab"}`)) != original {
				t.Fatal("changed a schema-accepted argument error")
			}
		})
	}
}

func TestDescribeSchemaFieldChoosesArticle(t *testing.T) {
	for _, tc := range []struct {
		name     string
		property map[string]any
		want     string
	}{
		{"object", map[string]any{"type": "object"}, "an object"},
		{"array", map[string]any{"type": "array", "maxItems": 3}, "an array, with at most 3 items"},
		{"string", map[string]any{"type": "string"}, "a string"},
		{"boolean", map[string]any{"type": "boolean"}, "a boolean"},
		{"integer", map[string]any{"type": "integer"}, "an integer"},
		{"integer bounds", map[string]any{"type": "integer", "minimum": 1, "maximum": 3}, "an integer from 1 through 3"},
		{"number", map[string]any{"type": "number"}, "a number"},
		{"number bounds", map[string]any{"type": "number", "minimum": 1, "maximum": 3}, "a number from 1 through 3"},
		{"number minimum", map[string]any{"type": "number", "minimum": 1}, "a number of at least 1"},
		{"number maximum", map[string]any{"type": "number", "maximum": 3}, "a number of at most 3"},
		{"unspecified", map[string]any{}, "a valid value"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := describeSchemaField(tc.property); got != tc.want {
				t.Fatalf("description = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestArgumentDiagnosticNestedConstraints(t *testing.T) {
	count := map[string]any{"type": "integer", "minimum": 1, "maximum": 3}
	object := map[string]any{"type": "object", "properties": map[string]any{"count": count}, "required": []string{"count"}, "additionalProperties": false}
	schema := map[string]any{"type": "object", "properties": map[string]any{
		"label":  map[string]any{"type": "string", "minLength": 2},
		"box":    object,
		"rows":   map[string]any{"type": "array", "items": object},
		"scores": map[string]any{"type": "array", "items": count},
	}, "required": []string{"label"}, "additionalProperties": false}
	for _, tc := range []struct{ name, raw, want, field string }{
		{"top missing", `{}`, "label is required.", "label"},
		{"nested missing", `{"label":"ok","box":{}}`, "box.count is required.", "box.count"},
		{"array missing", `{"label":"ok","rows":[{"count":1},{}]}`, "rows[1].count is required.", "rows[1].count"},
		{"top undeclared", `{"label":"ok","PRIVATE":"PRIVATE"}`, "An undeclared field was sent.", ""},
		{"nested undeclared", `{"label":"ok","box":{"count":1,"PRIVATE":"PRIVATE"}}`, "box has an undeclared field.", "box"},
		{"array undeclared", `{"label":"ok","rows":[{"count":1},{"count":1,"PRIVATE":"PRIVATE"}]}`, "rows[1] has an undeclared field.", "rows[1]"},
		{"top constraint", `{"label":"a"}`, "label must be a string, at least 2 characters long.", "label"},
		{"nested constraint", `{"label":"ok","box":{"count":4}}`, "box.count must be an integer from 1 through 3.", "box.count"},
		{"array object constraint", `{"label":"ok","rows":[{"count":1},{"count":4}]}`, "rows[1].count must be an integer from 1 through 3.", "rows[1].count"},
		{"array item constraint", `{"label":"ok","scores":[1,4]}`, "scores[1] must be an integer from 1 through 3.", "scores[1]"},
		{"deterministic first", `{"label":"a","box":{"count":4}}`, "box.count must be an integer from 1 through 3.", "box.count"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := explainInvalidArguments(invalidArguments(), schema, json.RawMessage(tc.raw))
			d := err.(*Diagnostic)
			body, _ := json.Marshal(d)
			if d.Message != tc.want || strings.Contains(string(body), "PRIVATE") {
				t.Fatalf("unexpected diagnostic: %s", body)
			}
			if tc.field != "" {
				fields, ok := d.Details.(map[string]any)
				if !ok || fields["field"] != tc.field {
					t.Fatal("missing declared field")
				}
				if strings.ContainsAny(tc.field, ".[") && len(fields) != 1 {
					t.Fatal("nested detail must contain only field")
				}
			}
			if strings.Contains(tc.name, "undeclared") && tc.field != "" && !strings.Contains(d.Action, "count") {
				t.Fatal("missing allowed declared field")
			}
		})
	}
	original := invalidArguments()
	if explainInvalidArguments(original, schema, json.RawMessage(`{"label":"ok","rows":[{"count":1}],"scores":[1]}`)) != original {
		t.Fatal("changed a schema-accepted argument error")
	}
	unsupported := map[string]any{"type": "object", "properties": map[string]any{"label": map[string]any{"allOf": []any{map[string]any{"type": "string"}}}}}
	if explainInvalidArguments(original, unsupported, json.RawMessage(`{"label":1}`)) != original {
		t.Fatal("unsupported constraint must keep original diagnostic")
	}
}

func TestArgumentDiagnosticItemScalarConstraints(t *testing.T) {
	for _, tc := range []struct {
		name, raw, want string
		item            map[string]any
	}{
		{"enum", `{"rows":["other"]}`, "rows[0] must be a string, one of first, second.", map[string]any{"type": "string", "enum": []string{"first", "second"}}},
		{"pattern", `{"rows":["lower"]}`, "rows[0] must be a string, matching ^[A-Z]+$.", map[string]any{"type": "string", "pattern": "^[A-Z]+$"}},
		{"length", `{"rows":["a"]}`, "rows[0] must be a string, from 2 through 3 characters long.", map[string]any{"type": "string", "minLength": 2, "maxLength": 3}},
		{"min items", `{"rows":[[]]}`, "rows[0] must be an array, with at least 1 item.", map[string]any{"type": "array", "minItems": 1}},
		{"max items", `{"rows":[[1,2]]}`, "rows[0] must be an array, with at most 1 items.", map[string]any{"type": "array", "maxItems": 1}},
		{"item range", `{"rows":[[]]}`, "rows[0] must be an array, with 1 through 3 items.", map[string]any{"type": "array", "minItems": 1, "maxItems": 3}},
		{"exact items", `{"rows":[[]]}`, "rows[0] must be an array, with exactly 1 item.", map[string]any{"type": "array", "minItems": 1, "maxItems": 1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			schema := map[string]any{"type": "object", "properties": map[string]any{"rows": map[string]any{"type": "array", "items": tc.item}}}
			d := explainInvalidArguments(invalidArguments(), schema, json.RawMessage(tc.raw)).(*Diagnostic)
			if d.Message != tc.want {
				t.Fatalf("got %q want %q", d.Message, tc.want)
			}
		})
	}
}

func TestArgumentDiagnosticDeclaredOrderAndUnsupportedShapes(t *testing.T) {
	original := invalidArguments()
	object := map[string]any{"type": "object", "properties": map[string]any{"first": map[string]any{"type": "string"}, "second": map[string]any{"type": "string"}}, "required": []string{"second", "first"}}
	top := explainInvalidArguments(original, object, json.RawMessage(`{}`)).(*Diagnostic)
	if top.Message != "second, first are required." {
		t.Fatalf("changed top-level declaration order: %q", top.Message)
	}
	nested := map[string]any{"type": "object", "properties": map[string]any{"box": object}}
	before, _ := json.Marshal(nested)
	for i := 0; i < 3; i++ {
		d := explainInvalidArguments(original, nested, json.RawMessage(`{"box":{}}`)).(*Diagnostic)
		if d.Message != "box.first is required." {
			t.Fatalf("non-deterministic nested missing: %q", d.Message)
		}
	}
	after, _ := json.Marshal(nested)
	if string(before) != string(after) {
		t.Fatal("changed shared declared schema")
	}
	for _, property := range []map[string]any{
		{"type": []string{"integer", "string"}},
		{"type": "object", "additionalProperties": map[string]any{"type": "integer"}},
		{"type": "array", "uniqueItems": true},
	} {
		schema := map[string]any{"type": "object", "properties": map[string]any{"box": property, "label": map[string]any{"type": "string"}}}
		if explainInvalidArguments(original, schema, json.RawMessage(`{"label":1}`)) != original {
			t.Fatal("unsupported schema shape must retain original diagnostic")
		}
	}
}

func TestDiagnosticForReviewQueueAdd(t *testing.T) {
	for _, def := range queueChangeDefinitions() {
		if def.name != "review_queue_add" {
			continue
		}
		raw := json.RawMessage(`{"expected_configuration_revision":2,"pull_number":4,"idempotency_key":"k","rounds":{"cli":{"maximum":"PRIVATE"}}}`)
		_, err := parseArguments(def.name, raw)
		d, ok := explainInvalidArguments(err, def.schema, raw).(*Diagnostic)
		if !ok || d.Details == nil {
			t.Fatal("missing field", d)
		}
		details, ok := d.Details.(map[string]any)
		if !ok || details["field"] != "rounds.cli.maximum" {
			t.Fatal(d)
		}
		return
	}
	t.Fatal("missing tool")
}

func TestDiagnosticForReviewPullSchedulingUpdate(t *testing.T) {
	for _, def := range reviewSchedulingDefinitions() {
		if def.name != "review_pull_scheduling_update" {
			continue
		}
		raw := json.RawMessage(`{"expected_revision":2,"pull_number":4,"idempotency_key":"k","paused":"PRIVATE"}`)
		_, err := reviewSchedulingArguments(def.name, raw)
		d, ok := explainInvalidArguments(err, def.schema, raw).(*Diagnostic)
		if !ok || d.Details == nil {
			t.Fatal("missing field", d)
		}
		details, ok := d.Details.(map[string]any)
		if !ok || details["field"] != "paused" {
			t.Fatal(d)
		}
		return
	}
	t.Fatal("missing tool")
}
