package backup

import "testing"

func TestBackupAcceptsRetentionProjectionAndRetiredVersionCounts(t *testing.T) {
	const report = `{"started_at":"2026-12-12T00:00:00Z","finished_at":"2026-12-12T00:00:01Z","dry_run":false,"deleted":{"review_retired_versions":1,"review_size_completions":2,"review_topology_claims":3},"error":""}`
	if !validRetentionReport(report) {
		t.Fatal("retention report with projection and retired version counts must be accepted")
	}
}
