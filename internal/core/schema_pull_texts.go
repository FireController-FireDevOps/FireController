package core

// Pull versions repeat their recent-run and latest-attempt summaries from one
// version to the next, so review_pull_texts stores each distinct summary once
// per project. A version names its texts by ID and leaves the summary column
// empty; a NULL ID means the summary is still in its own column. The digest is
// the SHA-256 of body.
const reviewPullTextsTableSQL = `CREATE TABLE review_pull_texts (
 id INTEGER PRIMARY KEY,
 project_id TEXT NOT NULL,
 digest BLOB NOT NULL CHECK (length(digest)=32),
 body TEXT NOT NULL,
 UNIQUE (project_id,digest)
)`

// ADD COLUMN cannot declare a composite key. With foreign key enforcement
// enabled, these references require each non-NULL text ID to exist, but do not
// require the text to belong to the version's project. These declarations are
// not installed here; activation must bring in the reviews domain's
// ValidatePullTexts implementation to check that project ownership.
const (
	reviewPullRunsTextColumnSQL     = `recent_runs_text INTEGER REFERENCES review_pull_texts(id)`
	reviewPullAttemptsTextColumnSQL = `latest_attempts_text INTEGER REFERENCES review_pull_texts(id)`
	reviewPullRunsTextIndexSQL      = `CREATE INDEX review_pull_versions_runs_text ON review_pull_versions(recent_runs_text) WHERE recent_runs_text IS NOT NULL`
	reviewPullAttemptsTextIndexSQL  = `CREATE INDEX review_pull_versions_attempts_text ON review_pull_versions(latest_attempts_text) WHERE latest_attempts_text IS NOT NULL`
)

// The summaries of a pull version aliased v, wherever they are stored.
const (
	reviewPullRunsSQL     = `COALESCE((SELECT t.body FROM review_pull_texts t WHERE t.id=v.recent_runs_text),v.recent_runs_json)`
	reviewPullAttemptsSQL = `COALESCE((SELECT t.body FROM review_pull_texts t WHERE t.id=v.latest_attempts_text),v.latest_attempts_json)`
)

// ReviewPullTextsBackfill names the online backfill that moves the summaries
// of versions older than this schema.
const ReviewPullTextsBackfill = "review_pull_texts"

const (
	reviewPullsViewSQL      = `CREATE VIEW review_pulls AS SELECT s.project_id AS project_id,s.snapshot_id AS snapshot_id,c.position AS position,c.number AS number,v.title AS title,v.state AS state,v.head_sha AS head_sha,v.base_ref AS base_ref,v.base_sha AS base_sha,v.ci_state AS ci_state,v.mergeability AS mergeability,v.complete AS complete,v.run_count AS run_count,v.attempt_count AS attempt_count,` + reviewPullRunsSQL + ` AS recent_runs_json,` + reviewPullAttemptsSQL + ` AS latest_attempts_json,v.metadata_json AS metadata_json FROM review_snapshots s CROSS JOIN review_workspace w ON w.project_id=s.project_id AND w.snapshot_id=s.snapshot_id CROSS JOIN review_current_pulls c ON c.project_id=s.project_id CROSS JOIN review_pull_memberships m ON c.project_id=m.project_id AND c.number=m.number AND c.start_revision=m.start_revision AND c.position=m.position CROSS JOIN review_pull_versions v ON m.project_id=v.project_id AND m.number=v.number AND m.version_revision=v.version_revision UNION ALL SELECT s.project_id AS project_id,s.snapshot_id AS snapshot_id,m.position AS position,m.number AS number,v.title AS title,v.state AS state,v.head_sha AS head_sha,v.base_ref AS base_ref,v.base_sha AS base_sha,v.ci_state AS ci_state,v.mergeability AS mergeability,v.complete AS complete,v.run_count AS run_count,v.attempt_count AS attempt_count,` + reviewPullRunsSQL + ` AS recent_runs_json,` + reviewPullAttemptsSQL + ` AS latest_attempts_json,v.metadata_json AS metadata_json FROM review_snapshots s CROSS JOIN review_pull_memberships m ON m.project_id=s.project_id AND m.start_revision<=s.revision AND (m.end_revision IS NULL OR s.revision<m.end_revision) CROSS JOIN review_pull_versions v ON m.project_id=v.project_id AND m.number=v.number AND m.version_revision=v.version_revision WHERE NOT EXISTS(SELECT 1 FROM review_workspace w WHERE w.project_id=s.project_id AND w.snapshot_id=s.snapshot_id)`
	reviewQueuePullsViewSQL = `CREATE VIEW review_queue_pulls AS SELECT s.project_id AS project_id,s.snapshot_id AS snapshot_id,CASE WHEN s.revision<=CAST(legacy.value AS INTEGER) THEN c.position ELSE q.key END AS position,c.number AS number,v.title AS title,v.state AS state,v.head_sha AS head_sha,v.base_ref AS base_ref,v.base_sha AS base_sha,v.ci_state AS ci_state,v.mergeability AS mergeability,v.complete AS complete,v.run_count AS run_count,v.attempt_count AS attempt_count,` + reviewPullRunsSQL + ` AS recent_runs_json,` + reviewPullAttemptsSQL + ` AS latest_attempts_json,v.metadata_json AS metadata_json FROM review_snapshots s CROSS JOIN review_workspace w ON w.project_id=s.project_id AND w.snapshot_id=s.snapshot_id CROSS JOIN review_queue_snapshots qs ON qs.project_id=s.project_id AND qs.snapshot_id=s.snapshot_id CROSS JOIN review_queue_versions qv ON qv.project_id=qs.project_id AND qv.id=qs.queue_version CROSS JOIN json_each(qv.queue_json) q LEFT JOIN metadata legacy ON legacy.key='review_queue_membership:legacy_positions:'||s.project_id CROSS JOIN review_current_pulls c ON c.project_id=s.project_id AND c.number=q.value CROSS JOIN review_pull_memberships m ON c.project_id=m.project_id AND c.number=m.number AND c.start_revision=m.start_revision AND c.position=m.position CROSS JOIN review_pull_versions v ON m.project_id=v.project_id AND m.number=v.number AND m.version_revision=v.version_revision UNION ALL SELECT s.project_id AS project_id,s.snapshot_id AS snapshot_id,CASE WHEN s.revision<=CAST(legacy.value AS INTEGER) THEN m.position ELSE q.key END AS position,m.number AS number,v.title AS title,v.state AS state,v.head_sha AS head_sha,v.base_ref AS base_ref,v.base_sha AS base_sha,v.ci_state AS ci_state,v.mergeability AS mergeability,v.complete AS complete,v.run_count AS run_count,v.attempt_count AS attempt_count,` + reviewPullRunsSQL + ` AS recent_runs_json,` + reviewPullAttemptsSQL + ` AS latest_attempts_json,v.metadata_json AS metadata_json FROM review_snapshots s CROSS JOIN review_queue_snapshots qs ON qs.project_id=s.project_id AND qs.snapshot_id=s.snapshot_id CROSS JOIN review_queue_versions qv ON qv.project_id=qs.project_id AND qv.id=qs.queue_version CROSS JOIN json_each(qv.queue_json) q LEFT JOIN metadata legacy ON legacy.key='review_queue_membership:legacy_positions:'||s.project_id CROSS JOIN review_pull_memberships m ON m.project_id=s.project_id AND m.number=q.value AND m.start_revision<=s.revision AND (m.end_revision IS NULL OR s.revision<m.end_revision) CROSS JOIN review_pull_versions v ON m.project_id=v.project_id AND m.number=v.number AND m.version_revision=v.version_revision WHERE NOT EXISTS(SELECT 1 FROM review_workspace w WHERE w.project_id=s.project_id AND w.snapshot_id=s.snapshot_id)`
)

// ReviewPullTextsStep brings the reviews domain to version 15. It copies no
// rows; ReviewPullTextsBackfill does that after startup.
var ReviewPullTextsStep = []string{
	reviewPullTextsTableSQL,
	`ALTER TABLE review_pull_versions ADD COLUMN ` + reviewPullRunsTextColumnSQL,
	`ALTER TABLE review_pull_versions ADD COLUMN ` + reviewPullAttemptsTextColumnSQL,
	reviewPullRunsTextIndexSQL,
	reviewPullAttemptsTextIndexSQL,
	`DROP VIEW review_pulls`,
	reviewPullsViewSQL,
	`DROP VIEW review_queue_pulls`,
	reviewQueuePullsViewSQL,
	BackfillPendingSQL(ReviewPullTextsBackfill),
}
