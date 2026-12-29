package mcpadapter

import (
	"strings"
	"testing"
)

func TestReviewDecisionHistoryDescriptionsExplainPaginationAndRetention(t *testing.T) {
	for name, defs := range map[string][]definition{"active lane audit": reviewLaneAuditDefinitions(), "scheduling": reviewSchedulingDefinitions()} {
		t.Run(name, func(t *testing.T) {
			for _, def := range defs {
				if def.name != "review_selection_decision_history" {
					continue
				}
				for _, fragment := range []string{"Newest first", "default 50", "maximum 100", "7 days", "256 entries per lane", "Missing history is not proof"} {
					if !strings.Contains(def.description, fragment) {
						t.Errorf("description omits %q: %s", fragment, def.description)
					}
				}
				properties := def.schema["properties"].(map[string]any)
				before := properties["before"].(map[string]any)
				limit := properties["limit"].(map[string]any)
				if before["type"] != "integer" || before["minimum"] != 1 || limit["minimum"] != 1 || limit["maximum"] != 100 {
					t.Fatal("argument bounds changed")
				}
				if d, _ := before["description"].(string); !strings.Contains(d, "Exclusive sequence cursor") || !strings.Contains(d, "older retained entries") {
					t.Errorf("before cursor guidance missing: %q", d)
				}
				if d, _ := limit["description"].(string); !strings.Contains(d, "default 50") || !strings.Contains(d, "maximum 100") {
					t.Errorf("limit guidance missing: %q", d)
				}
				return
			}
			t.Fatal("decision history definition missing")
		})
	}
}
