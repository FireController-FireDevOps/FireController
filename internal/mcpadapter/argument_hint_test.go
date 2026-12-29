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
