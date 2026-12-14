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

func TestRetentionReportAcceptsInstalledV7CaptureFailureAndQueueCounter(t *testing.T) {
	const report = `{"started_at":"2026-12-14T09:30:00Z","finished_at":"2026-12-14T09:30:01Z","dry_run":false,"deleted":{"review_queue_versions":3},"error":"hosted_captures_failed"}`
	if !validRetentionReport(report) {
		t.Fatal("the installed v7 pass report must be retained after cutover")
	}
}
