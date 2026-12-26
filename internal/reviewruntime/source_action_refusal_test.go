package reviewruntime

import (
	"fmt"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/core"
)

func TestActionRefusalReasonRetainsTypedIncomingFindings(t *testing.T) {
	const fallback = "admission_changed"
	const held = "routed_findings_pending"
	proven := &core.Error{Code: "review_held", Status: 409, Details: map[string]string{"reason": held}}
	for _, tc := range []struct {
		name string
		err  error
		want string
	}{
		{"typed hold", proven, held},
		{"wrapped typed hold", fmt.Errorf("local guard: %w", proven), held},
		{"unknown held reason", &core.Error{Code: "review_held", Status: 409, Details: map[string]string{"reason": "fixture_unknown"}}, fallback},
		{"other error code", &core.Error{Code: "fixture_other", Status: 409, Details: map[string]string{"reason": held}}, fallback},
		{"untyped error", fmt.Errorf("%s", held), fallback},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := actionRefusalReason(tc.err, fallback); got != tc.want {
				t.Fatalf("reason = %q, want %q", got, tc.want)
			}
		})
	}
}
