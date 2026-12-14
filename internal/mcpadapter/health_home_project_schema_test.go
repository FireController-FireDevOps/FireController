package mcpadapter

import (
	"encoding/json"
	"regexp"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/google/jsonschema-go/jsonschema"
)

func TestHealthSettingsSchemaAndArgumentsAcceptRetainedProjectIDs(t *testing.T) {
	for _, tool := range healthDefinitions() {
		if tool.name != "health_settings_replace" {
			continue
		}
		project := tool.schema["properties"].(map[string]any)["home_project"].(map[string]any)
		pattern := regexp.MustCompile(project["pattern"].(string))
		for _, id := range []string{"release.2026", "older-project", "project_" + strings.Repeat("a", 32), "release.\u00e9"} {
			arg, err := json.Marshal(map[string]string{"home_project": id, "idempotency_key": "ordinary-settings"})
			if err != nil {
				t.Fatal(err)
			}
			call, err := healthArguments("health_settings_replace", arg)
			chars := utf8.RuneCountInString(id)
			if err != nil || call.health.settings.OperationsHomeProjectID != id || !pattern.MatchString(id) ||
				chars < project["minLength"].(int) || chars > project["maxLength"].(int) {
				t.Fatalf("schema or arguments refused ordinary retained ID %q: %v", id, err)
			}
		}
		return
	}
	t.Fatal("health settings tool is missing")
}

func TestHealthReportSchemaMatchesReferenceKinds(t *testing.T) {
	for _, def := range healthDefinitions() {
		if def.name != "health_issue_report" {
			continue
		}
		raw, err := json.Marshal(def.schema)
		if err != nil {
			t.Fatal(err)
		}
		var schema jsonschema.Schema
		if err := json.Unmarshal(raw, &schema); err != nil {
			t.Fatal(err)
		}
		resolved, err := schema.Resolve(nil)
		if err != nil {
			t.Fatal(err)
		}
		for _, kind := range []string{"controller_fault", "wake_failed", "wake_stuck"} {
			for _, withReference := range []bool{false, true} {
				args := map[string]any{"kind": kind, "state": "open", "idempotency_key": "ordinary-report"}
				if withReference {
					args["reference"] = "job_" + strings.Repeat("a", 32)
				}
				encoded, err := json.Marshal(args)
				if err != nil {
					t.Fatal(err)
				}
				_, runtimeErr := healthArguments(def.name, encoded)
				want := !withReference || kind == "controller_fault"
				if schemaErr := resolved.Validate(args); (schemaErr == nil) != want || (runtimeErr == nil) != want {
					t.Errorf("kind %s with reference %t: valid=%t, schema=%v, arguments=%v", kind, withReference, want, schemaErr, runtimeErr)
				}
			}
		}
		return
	}
	t.Fatal("health report tool is missing")
}
