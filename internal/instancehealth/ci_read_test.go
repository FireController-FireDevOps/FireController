package instancehealth

import (
	"strings"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
)

// One warning per cause for operations, critical after an hour, cleared by
// itself once no PR still fails; kept as it is just after a restart.
func TestCIReadFailuresAlertOncePerCause(t *testing.T) {
	now := time.Date(2026, 12, 23, 11, 10, 0, 0, time.UTC)
	faults := []reviewprovider.CIReadFault{{Cause: "ci_provider_invalid_response_attempt", Pulls: 12, Repositories: []string{"acme/game"}, Since: now.Add(-13 * time.Minute)}}
	f := ciReadFailures(now, func(time.Time) ([]reviewprovider.CIReadFault, bool) { return faults, true })
	if !f.ok || f.resolveOnly != nil || len(f.problems) != 1 {
		t.Fatalf("failing: %+v", f)
	}
	o := f.problems[0]
	if o.kind != ciReadKind || o.subject != "ci_provider_invalid_response_attempt" || o.severity != "warning" || o.escalate != time.Hour ||
		o.recipient != "" || o.project != "" || len(o.detail) > 400 ||
		!strings.Contains(o.detail, "12 PRs in acme/game since 10:57 UTC") || !strings.Contains(o.detail, "merge gate approves none") {
		t.Fatalf("observation %+v", o)
	}

	f = ciReadFailures(now, func(time.Time) ([]reviewprovider.CIReadFault, bool) { return nil, true })
	if !f.ok || len(f.problems) != 0 || f.resolveOnly != nil {
		t.Fatalf("reads work again, so open issues clear: %+v", f)
	}
	f = ciReadFailures(now, func(time.Time) ([]reviewprovider.CIReadFault, bool) { return nil, false })
	if !f.ok || len(f.problems) != 0 || f.resolveOnly == nil || len(f.resolveOnly) != 0 {
		t.Fatalf("just restarted, so nothing clears yet: %+v", f)
	}
}

func TestCIReadStepsFitAndNameTheAction(t *testing.T) {
	if len(ciReadSteps) > 1400 || !strings.Contains(ciReadSteps, "review_ci_pass") || !strings.Contains(ciReadSteps, "fc reviews ci-pass") {
		t.Fatalf("%d bytes: %s", len(ciReadSteps), ciReadSteps)
	}
}
