package reviewexec

import (
	"context"
	"strconv"
)

// enrollmentSizePin identifies the exact open comparison a future enrollment
// caller has already selected. It is not permission or review allowance.
type enrollmentSizePin struct {
	project, head, baseSHA, baseRef, source string
	pull, revision                          int64
}

const enrollmentSizeEvidenceSQL = `SELECT json_extract(e.payload_json, ?8)
 FROM review_current_pulls c
 JOIN review_pull_memberships m ON m.project_id=c.project_id AND m.number=c.number
  AND m.start_revision=c.start_revision AND m.position=c.position AND m.end_revision IS NULL
 JOIN review_pull_versions v ON v.project_id=m.project_id AND v.number=m.number AND v.version_revision=m.version_revision
 JOIN review_snapshots s ON s.project_id=v.project_id AND s.revision=v.version_revision
 JOIN projects p ON p.id=s.project_id AND p.github_repository_id=s.repository_id
 JOIN events e ON e.project_id=s.project_id AND e.resource_id=s.snapshot_id AND e.revision=s.revision AND e.event_type='review.observed'
 WHERE c.project_id=?1 AND c.number=?2 AND v.state='open'
  AND v.head_sha=?3 AND v.base_sha=?4 AND v.base_ref=?5 AND s.source=?6 AND s.revision=?7
  AND (SELECT count(*) FROM events x WHERE x.project_id=s.project_id AND x.resource_id=s.snapshot_id
       AND x.revision=s.revision AND x.event_type='review.observed')=1
  AND json_extract(e.payload_json, '$.snapshot_id')=s.snapshot_id
  AND json_type(e.payload_json, ?8)='integer'
  AND json_type(v.metadata_json, '$.diff.files')='integer'
  AND json_extract(e.payload_json, ?8)=json_extract(v.metadata_json, '$.diff.files')`

// retainedEnrollmentFileCount supplies advisory input only. Missing, stale,
// ambiguous or unavailable evidence means zero so existing defaults can apply.
func retainedEnrollmentFileCount(ctx context.Context, q EvidenceQuery, pin enrollmentSizePin) int64 {
	if pin.project == "" || len(pin.head) != 40 || len(pin.baseSHA) != 40 || pin.baseRef == "" || pin.source == "" || pin.pull <= 0 || pin.revision <= 0 {
		return 0
	}
	path := `$.enrollment_files."` + strconv.FormatInt(pin.pull, 10) + `"`
	var files int64
	err := q.QueryRowContext(ctx, enrollmentSizeEvidenceSQL, pin.project, pin.pull, pin.head, pin.baseSHA, pin.baseRef, pin.source, pin.revision, path).Scan(&files)
	if err != nil || files < 1 || files > 100 {
		return 0
	}
	return files
}

// currentEnrollmentSizePin only describes a retained comparison; the evidence
// read independently requires the matching original observed event and snapshot.
func currentEnrollmentSizePin(ctx context.Context, q EvidenceQuery, project string, pull int64) enrollmentSizePin {
	pin := enrollmentSizePin{project: project, pull: pull}
	err := q.QueryRowContext(ctx, `SELECT v.head_sha,v.base_sha,v.base_ref,s.source,s.revision
 FROM review_current_pulls c
 JOIN review_pull_memberships m ON m.project_id=c.project_id AND m.number=c.number
  AND m.start_revision=c.start_revision AND m.position=c.position AND m.end_revision IS NULL
 JOIN review_pull_versions v ON v.project_id=m.project_id AND v.number=m.number AND v.version_revision=m.version_revision
 JOIN review_snapshots s ON s.project_id=v.project_id AND s.revision=v.version_revision
 WHERE c.project_id=? AND c.number=? AND v.state='open'`, project, pull).
		Scan(&pin.head, &pin.baseSHA, &pin.baseRef, &pin.source, &pin.revision)
	if err != nil {
		return enrollmentSizePin{}
	}
	return pin
}
