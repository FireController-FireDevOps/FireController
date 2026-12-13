package mcpadapter

import (
	"encoding/json"
	"testing"
)

func TestRetainedConnectorProjectSelectorsKeepExactIdentity(t *testing.T) {
	const project = "area/\u96ea \U0001f525"
	for _, ref := range []string{"area-handle", project} {
		payload, err := json.Marshal(map[string]string{"project": ref})
		if err != nil {
			t.Fatal(err)
		}
		if _, got, err := selectedConnectorProjectArguments(payload); err != nil || got != ref {
			t.Fatalf("retained project selector did not round-trip: %v", err)
		}
	}
}
