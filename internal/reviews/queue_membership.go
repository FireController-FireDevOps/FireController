package reviews

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"

	"github.com/benhook1013/FireController/internal/core"
)

const QueueMembershipDomain = "review_queue_membership"

var queueMembershipSchema = []core.SchemaObject{
	{Type: "table", Name: "review_queue_versions", Table: "review_queue_versions", SQL: `CREATE TABLE review_queue_versions (
 project_id TEXT NOT NULL REFERENCES projects(id),
 id TEXT NOT NULL CHECK(length(id)=64),
 queue_json TEXT NOT NULL CHECK(json_valid(queue_json) AND json_type(queue_json)='array'),
 PRIMARY KEY(project_id,id)
)`},
	{Type: "table", Name: "review_queue_snapshots", Table: "review_queue_snapshots", SQL: `CREATE TABLE review_queue_snapshots (
 project_id TEXT NOT NULL,
 snapshot_id TEXT NOT NULL,
 queue_version TEXT NOT NULL,
 PRIMARY KEY(project_id,snapshot_id),
 FOREIGN KEY(project_id,snapshot_id) REFERENCES review_snapshots(project_id,snapshot_id) ON DELETE CASCADE,
 FOREIGN KEY(project_id,queue_version) REFERENCES review_queue_versions(project_id,id)
)`},
	{Type: "index", Name: "review_queue_snapshot_versions", Table: "review_queue_snapshots", SQL: `CREATE INDEX review_queue_snapshot_versions ON review_queue_snapshots(project_id,queue_version,snapshot_id)`},
}

func ValidateQueueMembershipSchema(ctx context.Context, q HistoryQuery) error {
	if err := core.ValidateSchemaObjects(ctx, q, QueueMembershipDomain, queueMembershipSchema, sameDDL); err != nil {
		return err
	}
	return validateQueueMembershipIndexes(ctx, q)
}

// Canonical storage owns only the two composite primary keys. Additional
// uniqueness can refuse a legitimate queue version or snapshot link.
func validateQueueMembershipIndexes(ctx context.Context, q HistoryQuery) error {
	var additional bool
	err := q.QueryRowContext(ctx, `SELECT
 EXISTS(SELECT 1 FROM pragma_index_list('review_queue_versions') WHERE "unique"=1 AND origin<>'pk')
 OR EXISTS(SELECT 1 FROM pragma_index_list('review_queue_snapshots') WHERE "unique"=1 AND origin<>'pk')`).Scan(&additional)
	if err != nil {
		return err
	}
	if additional {
		return core.Fail("schema_invalid", "Queue membership storage has an additional unique index.", 500)
	}
	return nil
}

// ValidateAbsentQueueMembershipSchema checks that the absent domain can be installed.
func ValidateAbsentQueueMembershipSchema(ctx context.Context, q HistoryQuery) error {
	for _, object := range queueMembershipSchema {
		var occupied bool
		if err := q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM sqlite_schema WHERE name=? COLLATE NOCASE)`, object.Name).Scan(&occupied); err != nil {
			return err
		}
		if occupied {
			return core.Fail("schema_invalid", "An unstamped "+QueueMembershipDomain+" schema already has storage objects.", 500)
		}
	}
	return nil
}

func EnsureQueueMembershipSchema(ctx context.Context, store *core.Store) error {
	return store.EnsureCurrentSchema(ctx, QueueMembershipDomain, 2, queueMembershipSchema, sameDDL,
		func(ctx context.Context, conn *sql.Conn) error { return validateQueueMembershipIndexes(ctx, conn) })
}

// RetainQueueMembership deduplicates immutable orders within a project.
func RetainQueueMembership(ctx context.Context, q queueMembershipQueryWriter, project string, numbers []int64) (string, error) {
	if numbers == nil {
		numbers = []int64{}
	}
	if !validQueueMembership(numbers) {
		return "", validationError("Queue membership must contain unique positive pull request numbers.")
	}
	body, err := json.Marshal(numbers)
	if err != nil {
		return "", err
	}
	id := queueMembershipVersion(body)
	result, err := q.ExecContext(ctx, `INSERT INTO review_queue_versions(project_id,id,queue_json) VALUES(?,?,?)
 ON CONFLICT(project_id,id) DO NOTHING`, project, id, string(body))
	if err != nil {
		return "", err
	}
	count, err := result.RowsAffected()
	if err != nil {
		return "", err
	}
	if count == 0 {
		var retained string
		err = q.QueryRowContext(ctx, `SELECT queue_json FROM review_queue_versions
 WHERE project_id=? AND id=?`, project, id).Scan(&retained)
		if errors.Is(err, sql.ErrNoRows) || err == nil && retained != string(body) {
			return "", historyInconsistent()
		}
		if err != nil {
			return "", err
		}
	}
	return id, nil
}

func queueMembershipVersion(body []byte) string {
	hash := sha256.Sum256(body)
	return hex.EncodeToString(hash[:])
}

func validQueueMembership(numbers []int64) bool {
	seen := make(map[int64]bool, len(numbers))
	for _, number := range numbers {
		if number < 1 || number > 2147483647 || seen[number] {
			return false
		}
		seen[number] = true
	}
	return true
}

// Link the exact published selection before advancing any dependent projection.
func (w *historySnapshotWrite) linkQueueMembership(ctx context.Context, tx *sql.Tx, snapshot string, previousRevision int64) error {
	if w.executionQueueVersion != "" {
		_, err := w.exec(ctx, tx, `INSERT INTO review_queue_snapshots(project_id,snapshot_id,queue_version) VALUES(?,?,?)`,
			w.project, snapshot, w.executionQueueVersion)
		return err
	}
	queueChanged := previousRevision == 0
	for _, change := range w.pending {
		if queueChanged {
			break
		}
		switch change.spec.current {
		case historyRetiredRecord.current:
			queueChanged = true
		case historyPullRecord.current:
			// A pull's retained intervals do not overlap. Seek the latest one
			// first so a review-only or ended row cannot force an archive scan.
			const placementChanged = `WITH revisions(revision) AS (VALUES(?3),(?4))
 SELECT count(DISTINCT COALESCE((
 SELECT CASE WHEN (m.end_revision IS NULL OR m.end_revision>revisions.revision) AND v.delivery_selected=1
 THEN m.position END
 FROM (
 SELECT project_id,number,version_revision,end_revision,position FROM review_pull_memberships
 WHERE project_id=?1 AND number=?2 AND start_revision<=revisions.revision
 ORDER BY start_revision DESC LIMIT 1
 ) m JOIN review_pull_versions v
 ON (v.project_id,v.number,v.version_revision)=(m.project_id,m.number,m.version_revision)
 ),-1))>1 FROM revisions`
			if err := w.scan(ctx, tx, placementChanged, []any{w.project, change.keys[0], previousRevision, w.revision}, &queueChanged); err != nil {
				return err
			}
		}
	}
	if !queueChanged {
		result, err := w.exec(ctx, tx, `INSERT INTO review_queue_snapshots(project_id,snapshot_id,queue_version)
 SELECT s.project_id,?1,q.queue_version FROM review_snapshots s
 JOIN review_queue_snapshots q USING(project_id,snapshot_id)
 WHERE s.project_id=?2 AND s.revision=?3`, snapshot, w.project, previousRevision)
		if err != nil {
			return err
		}
		count, err := result.RowsAffected()
		if err != nil || count == 1 {
			return err
		}
	}
	rows, err := tx.QueryContext(ctx, `SELECT c.number FROM review_current_pulls c
 JOIN review_pull_memberships m
 ON (m.project_id,m.number,m.start_revision,m.position)=(c.project_id,c.number,c.start_revision,c.position)
 JOIN review_pull_versions v ON (v.project_id,v.number,v.version_revision)=(m.project_id,m.number,m.version_revision)
 WHERE c.project_id=? AND v.delivery_selected=1 AND NOT EXISTS (
 SELECT 1 FROM review_current_retired r WHERE (r.project_id,r.number)=(c.project_id,c.number)
 ) ORDER BY c.position`, w.project)
	if err != nil {
		return err
	}
	defer rows.Close()
	var numbers []int64
	for rows.Next() {
		var number int64
		if err := rows.Scan(&number); err != nil {
			return err
		}
		numbers = append(numbers, number)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	version, err := RetainQueueMembership(ctx, tx, w.project, numbers)
	if err != nil {
		return err
	}
	_, err = w.exec(ctx, tx, `INSERT INTO review_queue_snapshots(project_id,snapshot_id,queue_version)
 VALUES(?,?,?)`, w.project, snapshot, version)
	return err
}

func snapshotExecutionMembership(ctx context.Context, q HistoryQuery, project, snapshot string) ([]int64, error) {
	if snapshot == "" {
		return []int64{}, nil
	}
	var version string
	var raw []byte
	err := q.QueryRowContext(ctx, `SELECT qs.queue_version,qv.queue_json FROM review_queue_snapshots qs
 JOIN review_queue_versions qv ON (qv.project_id,qv.id)=(qs.project_id,qs.queue_version)
 WHERE (qs.project_id,qs.snapshot_id)=(?,?)`, project, snapshot).Scan(&version, &raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, historyInconsistent()
	}
	if err != nil {
		return nil, err
	}
	return decodeQueueMembership(version, raw)
}

func decodeQueueMembership(version string, raw []byte) ([]int64, error) {
	var members []int64
	if json.Unmarshal(raw, &members) != nil || members == nil || !validQueueMembership(members) || queueMembershipVersion(raw) != version {
		return nil, historyInconsistent()
	}
	return members, nil
}

// configuredExecutionMembership reads the shared configuration/snapshot
// reference. Execution journals without a published Delivery workspace and
// standalone workspaces have no shared membership to enforce.
func configuredExecutionMembership(ctx context.Context, q HistoryQuery, project string) ([]int64, error) {
	var hasExecution bool
	if err := q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM sqlite_schema WHERE name='review_execution_config' AND type='table')`).Scan(&hasExecution); err != nil || !hasExecution {
		return nil, err
	}
	var version string
	var raw []byte
	err := q.QueryRowContext(ctx, `SELECT qs.queue_version,qv.queue_json
 FROM review_workspace w
 JOIN review_queue_snapshots qs ON (qs.project_id,qs.snapshot_id)=(w.project_id,w.snapshot_id)
 JOIN review_queue_versions qv ON (qv.project_id,qv.id)=(qs.project_id,qs.queue_version)
 JOIN review_execution_config c ON c.project_id=w.project_id
  AND c.revision=(SELECT max(latest.revision) FROM review_execution_config latest WHERE latest.project_id=w.project_id)
 WHERE w.project_id=? AND qs.queue_version=(CASE WHEN json_valid(c.body_json) THEN json_extract(c.body_json,'$.queue') END)`, project).Scan(&version, &raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return decodeQueueMembership(version, raw)
}

func executionOwnsQueue() error {
	return core.Fail("execution_queue_membership_required", "Use execution queue operations to change this project's enrolled PRs or their order.", 409)
}

// ErrQueueMembershipInconsistent signals invalid retained content, not a failed
// storage read. Backup inventory uses this distinction when classifying errors.
var ErrQueueMembershipInconsistent = errors.New("retained queue membership is inconsistent")

// ValidateInlineQueueConfigurationSnapshot checks an unstamped predecessor
// without accessing membership tables absent from that layout.
func ValidateInlineQueueConfigurationSnapshot(ctx context.Context, q HistoryQuery) error {
	var hasReference bool
	err := q.QueryRowContext(ctx, `SELECT EXISTS(
 SELECT 1 FROM (
 SELECT CASE WHEN json_valid(body_json) THEN CASE WHEN json_type(body_json,'$.queue')='text'
 THEN json_extract(body_json,'$.queue') END END AS queue FROM review_execution_config
 )
 WHERE length(queue)=64 AND length(CAST(queue AS BLOB))=64 AND queue NOT GLOB '*[^0-9a-fA-F]*'
)`).Scan(&hasReference)
	if err == nil && hasReference {
		return ErrQueueMembershipInconsistent
	}
	return err
}

func ValidateQueueMembershipSnapshot(ctx context.Context, q HistoryQuery, configurations bool) error {
	rows, err := q.QueryContext(ctx, `SELECT id,queue_json FROM review_queue_versions`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var version string
		var body []byte
		if err := rows.Scan(&version, &body); err != nil {
			return err
		}
		if _, err := decodeQueueMembership(version, body); err != nil {
			return ErrQueueMembershipInconsistent
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	var missing bool
	err = q.QueryRowContext(ctx, `SELECT EXISTS(
 SELECT 1 FROM review_snapshots s WHERE s.source='execution-queue'
 AND NOT EXISTS(SELECT 1 FROM review_queue_snapshots qs
 WHERE (qs.project_id,qs.snapshot_id)=(s.project_id,s.snapshot_id)))`).Scan(&missing)
	if err == nil && missing {
		return ErrQueueMembershipInconsistent
	}
	if err != nil || !configurations {
		return err
	}

	err = q.QueryRowContext(ctx, `SELECT EXISTS(
 SELECT 1 FROM review_execution_config c
 WHERE (CASE WHEN json_valid(c.body_json) THEN json_type(c.body_json,'$.queue') END)='text'
 AND NOT EXISTS(SELECT 1 FROM review_queue_versions v WHERE v.project_id=c.project_id
 AND v.id=(CASE WHEN json_valid(c.body_json) THEN json_extract(c.body_json,'$.queue') END))
)`).Scan(&missing)
	if err == nil && missing {
		return ErrQueueMembershipInconsistent
	}
	return err
}

type queueMembershipWriter interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}

type queueMembershipQueryWriter interface {
	HistoryQuery
	queueMembershipWriter
}

// StoredQueueConfiguration replaces the wire queue array with its version
// reference. JSON field order stays stable for the historic config decoders.
func StoredQueueConfiguration(ctx context.Context, q queueMembershipQueryWriter, project, wire string, numbers []int64) (string, error) {
	version, err := RetainQueueMembership(ctx, q, project, numbers)
	if err != nil {
		return "", err
	}
	var stored string
	err = q.QueryRowContext(ctx, "SELECT json_set(?, '$.queue', ?)", wire, version).Scan(&stored)
	return stored, err
}

// ResolveQueueConfiguration accepts pre-migration arrays and hydrates new
// references from the single membership store before existing validation.
func ResolveQueueConfiguration(ctx context.Context, q HistoryQuery, project, body string) (string, error) {
	var fields struct {
		Queue json.RawMessage `json:"queue"`
	}
	if json.Unmarshal([]byte(body), &fields) != nil || len(fields.Queue) == 0 || fields.Queue[0] != '"' {
		return body, nil
	}
	var version string
	if json.Unmarshal(fields.Queue, &version) != nil || len(version) != sha256.Size*2 {
		return body, nil
	}
	if _, err := hex.DecodeString(version); err != nil {
		return body, nil
	}
	// Guard SQLite's JSON operators with its own validator. A NULL result
	// describes local retained data, not a query or context failure.
	var restored sql.NullString
	var members []byte
	err := q.QueryRowContext(ctx, `SELECT queue_json, CASE WHEN json_valid(?1) AND json_valid(queue_json)
 THEN CASE WHEN json(?1)=?1 THEN json_set(?1, '$.queue', json(queue_json)) ELSE ?1 END END FROM review_queue_versions
 WHERE project_id=? AND id=?`, body, project, version).Scan(&members, &restored)
	if errors.Is(err, sql.ErrNoRows) || err == nil && (!restored.Valid || queueMembershipVersion(members) != version) {
		return "", historyInconsistent()
	}
	return restored.String, err
}
