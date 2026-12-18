package reviewexec

import (
	"net/http"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
)

// Deferring is a decision not to fix. A high or critical finding that is not
// fixed here still needs fixing, so it is routed (unassigned is fine) instead.
func severeFinding(evidence ReviewEvidence, finding int64) bool {
	if finding < 0 || finding >= int64(len(evidence.Capture.Review.Findings)) {
		return false
	}
	return severeSourceFinding(evidence.Capture.Review.Findings[finding], evidence.Capture.Hosted != nil)
}

func severeSourceFinding(f reviewprovider.ParsedFinding, hosted bool) bool {
	severity := f.Severity
	if (severity == "" || severity == "unknown") && hosted {
		severity = reviewprovider.HostedDisplaySeverity(f.Detail)
	}
	return reviewprovider.SevereSeverity(severity)
}

func deferRefused() error {
	return core.Fail("defer_refused", "A high or critical finding cannot be deferred: fix it, or route it (unassigned is fine).", http.StatusConflict)
}
