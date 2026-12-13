package mcpadapter

import "testing"

func TestExistingManagementRevisionMinimaMatchOperations(t *testing.T) {
	want := map[string]int{
		"history_collection_resume": 1,
		"history_collection_cancel": 1,
		"publication_unpublish":     0,
	}
	for _, def := range existingManagementDefinitions() {
		if minimum, ok := want[def.name]; ok {
			properties := def.schema["properties"].(map[string]any)
			revision := properties["expected_revision"].(map[string]any)
			if got := revision["minimum"]; got != minimum {
				t.Errorf("%s minimum = %v, want %d", def.name, got, minimum)
			}
			delete(want, def.name)
		}
	}
	if len(want) != 0 {
		t.Fatalf("missing management definitions: %v", want)
	}
}
