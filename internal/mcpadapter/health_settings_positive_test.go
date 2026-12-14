package mcpadapter

import (
	"strings"
	"testing"
)

func TestHealthSettingsAcceptsOmittedAndEmptyOperators(t *testing.T) {
	project := "project_" + strings.Repeat("a", 32)
	for _, fields := range []string{"", `,"operators":[]`} {
		body := `{"home_project":"` + project + `","idempotency_key":"ordinary-settings"` + fields + `}`
		args, err := healthArguments("health_settings_replace", []byte(body))
		if err != nil || args.health.settings.OperationsHomeProjectID != project || len(args.health.settings.Operators) != 0 {
			t.Fatal("ordinary empty operator settings failed", err)
		}
	}
}
