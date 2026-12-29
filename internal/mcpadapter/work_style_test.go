package mcpadapter

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/google/jsonschema-go/jsonschema"
)

func TestWorkStyleArguments(t *testing.T) {
	basis := strings.Repeat("a", 64)
	good := `{"style":"develop","amount":"standard","branch":"next","changes":{"settings.review.auto_restack":""},"basis":"` + basis + `","idempotency_key":"k","target_project":"project_1","target_worker":"worker_1"}`
	args, err := parseWorkStyle(workStyleSet, json.RawMessage(good))
	got := args.workStyle
	if err != nil || got.request.Style != "develop" || got.request.Amount != "standard" || got.request.Branch != "next" || got.request.Basis != basis || len(got.request.Changes) != 1 || got.key != "k" || got.project != "project_1" || got.worker != "worker_1" {
		t.Fatal(got, err)
	}
	for _, bad := range []string{
		strings.Replace(good, `"target_project":"project_1",`, "", 1),
		strings.Replace(good, `"amount":"standard",`, "", 1),
		strings.Replace(good, `"style":"develop"`, `"style":"other"`, 1),
		strings.Replace(good, basis, "short", 1),
		strings.Replace(good, `"idempotency_key":"k",`, "", 1),
		strings.Replace(good, `"branch":"next"`, `"surprise":"next"`, 1),
	} {
		if _, err := parseWorkStyle(workStyleSet, json.RawMessage(bad)); err == nil {
			t.Error("accepted", bad)
		}
	}
	if _, err := parseWorkStyle(workStyleRead, json.RawMessage(`{"branch":"../x"}`)); err == nil {
		t.Error("accepted a branch name git refuses")
	}
}

func TestWorkStyleBranchBoundsMatchSharedValidator(t *testing.T) {
	for _, definition := range workStyleDefinitions() {
		t.Run(definition.name, func(t *testing.T) {
			encoded, err := json.Marshal(definition.schema)
			if err != nil {
				t.Fatal(err)
			}
			var schema jsonschema.Schema
			if err := json.Unmarshal(encoded, &schema); err != nil {
				t.Fatal(err)
			}
			resolved, err := schema.Resolve(nil)
			if err != nil {
				t.Fatal(err)
			}
			for _, tc := range []struct {
				name, branch       string
				schemaOK, parserOK bool
			}{
				{"ascii boundary", strings.Repeat("a", 200), true, true},
				{"ascii over", strings.Repeat("a", 201), false, false},
				{"utf8 boundary", strings.Repeat("é", 100), true, true},
				{"utf8 over bytes only", strings.Repeat("é", 101), true, false},
				{"utf8 over characters", strings.Repeat("é", 201), false, false},
			} {
				t.Run(tc.name, func(t *testing.T) {
					input := map[string]any{"branch": tc.branch}
					if definition.name == workStyleSet {
						input["style"], input["amount"], input["basis"], input["idempotency_key"] = "develop", "standard", strings.Repeat("a", 64), "k"
					}
					raw, err := json.Marshal(input)
					if err != nil {
						t.Fatal(err)
					}
					_, parserErr := parseWorkStyle(definition.name, raw)
					if schemaErr := resolved.Validate(input); (schemaErr == nil) != tc.schemaOK || (parserErr == nil) != tc.parserOK {
						t.Fatalf("schema=%v (want %v), parser=%v (want %v)", schemaErr, tc.schemaOK, parserErr, tc.parserOK)
					}
				})
			}
			branch := definition.schema["properties"].(map[string]any)["branch"].(map[string]any)
			if !strings.Contains(branch["description"].(string), "200 UTF-8 bytes") {
				t.Error("schema description must explain the additional byte limit")
			}
		})
	}
}
