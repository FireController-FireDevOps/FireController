package client

import "testing"

func TestQueueRemovalDetailsKeepOnlyValidOperationIdentifier(t *testing.T) {
	c := Client{token: "fixture-credential-secret", credentialFile: "/fixture/private/credential"}
	for _, tc := range []struct {
		id   string
		keep bool
	}{
		{"review_operation_aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", true},
		{"not-an-operation", false},
	} {
		details := c.safeDetails(map[string]any{"operation_id": tc.id, "other": "not allowed"}, "review_queue_operation_pending")
		if !tc.keep {
			if details != nil {
				t.Fatalf("retained malformed operation: %v", details)
			}
			continue
		}
		fields, ok := details.(map[string]any)
		if !ok || len(fields) != 1 || fields["operation_id"] != tc.id {
			t.Fatalf("expected only the validated operation identifier: %v", details)
		}
	}
}
