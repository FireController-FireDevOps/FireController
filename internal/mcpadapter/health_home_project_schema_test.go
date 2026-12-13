package mcpadapter

import (
	"encoding/json"
	"regexp"
	"strings"
	"testing"
	"unicode/utf8"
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
