package reviewruntime

import (
	"errors"
	"fmt"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/core"
)

func TestHostedAllowancePreparationPreservesExactRoutedHold(t *testing.T) {
	routed := reviewHold("routed_findings_pending")
	wrapped := fmt.Errorf("allowance preparation: %w", routed)
	if got := hostedAllowancePreparationHold(wrapped); got != wrapped || !errors.Is(got, routed) {
		t.Fatalf("lost exact typed routed hold: %v", got)
	}
	for _, prior := range []error{reviewHold("source_changed"), core.Fail("access_denied", "Access required.", 403), core.Fail("hosted_unavailable", "Hosted unavailable.", 503)} {
		got := hostedAllowancePreparationHold(prior)
		var refusal *core.Error
		if !errors.As(got, &refusal) || refusal.Code != "review_held" {
			t.Fatalf("unexpected generic allowance refusal: %v", got)
		}
		if details, ok := refusal.Details.(map[string]string); !ok || details["reason"] != "hosted_allowance_unproven" {
			t.Fatalf("unrelated allowance error escaped generic hold: %v", got)
		}
	}
}
