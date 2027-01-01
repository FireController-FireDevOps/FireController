package reviewexec

import (
	"context"
	"database/sql"
)

// A live report has one current version even after corrections or retiming.
// A Hosted release is not another finding. Never join through operations,
// filter by head, or infer work from frozen totals or finalization.
const openSubagentFindings = `
 FROM review_current_runs c
 CROSS JOIN review_run_memberships m ON m.project_id=c.project_id AND m.id=c.id AND m.start_revision=c.start_revision
 CROSS JOIN review_run_versions v ON v.project_id=m.project_id AND v.id=m.id AND v.version_revision=m.version_revision
 CROSS JOIN review_finding_versions f ON f.project_id=v.project_id AND f.run_id=v.id AND f.run_version_revision=v.version_revision
 WHERE c.project_id=?1 AND v.source='worker-subagent' AND v.channel='subagent'
 AND (f.disposition='unadjudicated' OR (f.disposition='accepted' AND f.fix_sha=''))`

func subagentPending(ctx context.Context, tx *sql.Tx, project string, number int64) (int64, error) {
	var count int64
	err := tx.QueryRowContext(ctx, "SELECT count(*)"+openSubagentFindings+" AND c.pull_number=?2", project, number).Scan(&count)
	return count, err
}
