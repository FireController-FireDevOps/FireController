package backup

import (
	"fmt"
	"testing"
)

func TestRetainedCaptureAndInternalsReportVocabulary(t *testing.T) {
	for _, reason := range []string{"", "captures_failed", "review_internals_failed"} {
		report := fmt.Sprintf(`{"started_at":"2026-12-03T10:00:00Z","finished_at":"2026-12-03T10:00:01Z","dry_run":false,"deleted":{"capture_files":0,"review_hosted_observations":2,"review_hosted_capture_releases":2,"events":2},"error":%q}`, reason)
		if !validRetentionReport(report) {
			t.Fatalf("ordinary report with outcome %q was refused", reason)
		}
	}
}
