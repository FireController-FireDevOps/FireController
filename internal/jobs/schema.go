package jobs

import (
	"context"

	"github.com/FireController-FireDevOps/FireController/internal/core"
)

// These expressions normalize RFC3339Nano without rounding fractional seconds.
const progressTimestampZone = "CASE WHEN substr(created_at,-1)='Z' THEN 1 ELSE 6 END"
const ProgressTimestampSeconds = "unixepoch(substr(created_at,1,19)||substr(created_at,-(" + progressTimestampZone + ")))"
const ProgressTimestampNanos = "CAST(substr((CASE WHEN substr(created_at,20,1)='.' THEN substr(created_at,21,length(created_at)-20-(" + progressTimestampZone + ")) ELSE '' END)||'000000000',1,9) AS INTEGER)"

// Treat rows without a parseable second as protected, as the old retention
// ranking did. One sentinel past SQLite's date range keeps them first.
const ProgressRetentionSeconds = "COALESCE(" + ProgressTimestampSeconds + ",253402300800)"
const ProgressRetentionDomain = "job_progress_retention"

const AssignmentProvenanceDomain = "job_assignment_provenance"

const JobChangesDomain = "job_change_entries"

const workerStatusIndexName = "jobs_project_worker_status_order"

// EnsureSchema checks the jobs domains during exclusive startup, before the
// API begins serving requests. Runtime handlers never perform schema changes.
func EnsureSchema(ctx context.Context, store *core.Store) error {
	for _, domain := range []string{"jobs", ProgressRetentionDomain, WakeApprovalDomain, AssignmentProvenanceDomain, JobChangesDomain, TypedWaitAuditDomain} {
		if err := store.EnsureSchema(ctx, domain); err != nil {
			return err
		}
	}
	return nil
}
