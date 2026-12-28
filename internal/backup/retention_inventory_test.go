package backup

import (
	"context"
	"testing"
)

func TestRetentionMetadataDistinguishesCancellationFromCorruption(t *testing.T) {
	f := newRestoreFixture(t)
	if _, err := f.store.DB().Exec(`INSERT INTO metadata(key,value) VALUES('retention:last_pass','invalid')`); err != nil {
		t.Fatal(err)
	}
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	backupCode(t, validateRetentionMetadata(cancelled, f.store.DB(), 4), "backup_unavailable")
	backupCode(t, validateRetentionMetadata(t.Context(), f.store.DB(), 4), "backup_invalid")
}

// A live retention pass that pruned superseded Hosted captures reports them;
// that report must not make the source invalid for startup or backup.
func TestRetentionReportAcceptsHostedCapturePrune(t *testing.T) {
	report := `{"started_at":"2026-12-04T10:38:31.823613242Z","finished_at":"2026-12-04T10:38:36.097079283Z","dry_run":false,"deleted":{"events":9,"hosted_capture_files":5861},"error":""}`
	if !validRetentionReport(report) {
		t.Fatal("hosted capture prune report refused")
	}
}
