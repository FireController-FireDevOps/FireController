package reviews

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"

	"github.com/benhook1013/FireController/internal/core"
	"github.com/benhook1013/FireController/internal/strictjson"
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

func queueMembershipSet(numbers []int64) map[int64]bool {
	members := make(map[int64]bool, len(numbers))
	for _, number := range numbers {
		members[number] = true
	}
	return members
}

// Load the previous immutable selection once. The first observation has no
// previous snapshot and establishes its own selection.
func (w *historySnapshotWrite) loadPriorQueue(ctx context.Context, tx *sql.Tx) error {
	if w.priorQueueLoaded || w.revision == 1 {
		return nil
	}
	var raw []byte
	err := w.scan(ctx, tx, `SELECT qv.id,qv.queue_json FROM review_snapshots s
 JOIN review_queue_snapshots qs USING(project_id,snapshot_id)
 JOIN review_queue_versions qv ON (qv.project_id,qv.id)=(qs.project_id,qs.queue_version)
 WHERE (s.project_id,s.revision)=(?,?)`, []any{w.project, w.revision - 1}, &w.priorQueueVersion, &raw)
	if errors.Is(err, sql.ErrNoRows) {
		return historyInconsistent()
	}
	if err != nil {
		return err
	}
	prior, err := decodeQueueMembership(w.priorQueueVersion, raw)
	if err != nil {
		return err
	}
	w.priorQueueMembers = queueMembershipSet(prior)
	if w.executionQueueVersion == "" && integratedQueueAuthority(ctx) {
		configured, err := configuredExecutionMembership(ctx, w.historyRead(tx), w.project)
		if err != nil {
			return err
		}
		if configured != nil && !slices.Equal(configured, prior) {
			return historyInconsistent()
		}
		w.priorQueueConfigured = configured != nil
	} else if w.executionQueueVersion == "" {
		var installed bool
		if err := w.scan(ctx, tx, `SELECT EXISTS(SELECT 1 FROM sqlite_schema WHERE name='review_execution_config' AND type='table')`, nil, &installed); err != nil {
			return err
		}
		if installed {
			err = w.scan(ctx, tx, `SELECT COALESCE((
 SELECT CASE WHEN json_valid(body_json) THEN json_extract(body_json,'$.queue')=? END
 FROM review_execution_config WHERE project_id=? ORDER BY revision DESC LIMIT 1),0)`,
				[]any{w.priorQueueVersion, w.project}, &w.priorQueueConfigured)
			if err != nil {
				return err
			}
		}
	}
	w.priorQueueLoaded = true
	return nil
}

// Link the exact published selection before advancing any dependent projection.
func (w *historySnapshotWrite) linkQueueMembership(ctx context.Context, tx *sql.Tx, snapshot string, previousRevision int64) error {
	version := w.executionQueueVersion
	if version == "" {
		if err := w.loadPriorQueue(ctx, tx); err != nil {
			return err
		}
		version = w.priorQueueVersion
		if !w.priorQueueConfigured {
			queueChanged := previousRevision == 0 || w.queuePlacementChanged
			for number, selected := range w.selectedPulls {
				queueChanged = queueChanged || selected != w.priorQueueMembers[number]
			}
			for _, change := range w.pending {
				switch change.spec.current {
				case historyRetiredRecord.current:
					number := change.keys[0].(int64)
					if change.values == nil {
						if _, touched := w.selectedPulls[number]; !touched {
							restored, err := w.previouslyEnrolledRetirement(ctx, tx, number)
							if err != nil {
								return err
							}
							if restored {
								w.selectedPulls[number] = true
								queueChanged = true
							}
						}
					} else if w.priorQueueMembers[number] {
						queueChanged = true
					}
				case historyPullRecord.current:
					if change.values == nil && w.priorQueueMembers[change.keys[0].(int64)] {
						queueChanged = true
					}
				}
			}
			if queueChanged {
				var err error
				version, err = w.retainStandaloneQueue(ctx, tx)
				if err != nil {
					return err
				}
			}
		}
	}
	_, err := w.exec(ctx, tx, `INSERT INTO review_queue_snapshots(project_id,snapshot_id,queue_version)
 VALUES(?,?,?)`, w.project, snapshot, version)
	return err
}

// Clearing a retirement by itself can reveal an otherwise unchanged parent.
// A full observation that dropped that parent already removed its current row.
func (w *historySnapshotWrite) previouslyEnrolledRetirement(ctx context.Context, tx *sql.Tx, number int64) (bool, error) {
	var selected bool
	err := w.scan(ctx, tx, `SELECT EXISTS(
 SELECT 1 FROM review_current_pulls c
 CROSS JOIN review_retired_memberships r ON (r.project_id,r.number,r.end_revision)=(c.project_id,c.number,?3)
 JOIN review_retired_versions rv ON (rv.project_id,rv.number,rv.version_revision)=(r.project_id,r.number,r.version_revision)
 WHERE (c.project_id,c.number)=(?1,?2) AND rv.delivery_owned=1)`, []any{w.project, number, w.revision}, &selected)
	return selected, err
}

func (w *historySnapshotWrite) retainStandaloneQueue(ctx context.Context, tx *sql.Tx) (string, error) {
	selected := make([]int64, 0, len(w.priorQueueMembers)+len(w.selectedPulls))
	for number := range w.priorQueueMembers {
		if keep, touched := w.selectedPulls[number]; !touched || keep {
			selected = append(selected, number)
		}
	}
	for number, keep := range w.selectedPulls {
		if keep && !w.priorQueueMembers[number] {
			selected = append(selected, number)
		}
	}
	rows, err := tx.QueryContext(ctx, `SELECT c.number FROM json_each(?1) selected
 CROSS JOIN review_current_pulls c ON c.project_id=?2 AND c.number=selected.value
 WHERE NOT EXISTS (
 SELECT 1 FROM review_current_retired r WHERE (r.project_id,r.number)=(c.project_id,c.number)
 ) ORDER BY c.position`, mustJSON(selected), w.project)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	var numbers []int64
	for rows.Next() {
		var number int64
		if err := rows.Scan(&number); err != nil {
			return "", err
		}
		numbers = append(numbers, number)
	}
	if err := rows.Err(); err != nil {
		return "", err
	}
	return RetainQueueMembership(ctx, tx, w.project, numbers)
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
func legacyConfiguredExecutionMembership(ctx context.Context, q HistoryQuery, project string) ([]int64, error) {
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

type integratedQueueAuthorityKey struct{}

// WithIntegratedQueueAuthority joins Execution and Delivery in the live
// daemon's transactions, not in independent component or offline stores.
func WithIntegratedQueueAuthority() core.OpenOption {
	return core.WithTransactionContext(func(ctx context.Context) context.Context {
		return context.WithValue(ctx, integratedQueueAuthorityKey{}, true)
	})
}

func integratedQueueAuthority(ctx context.Context) bool {
	enabled, _ := ctx.Value(integratedQueueAuthorityKey{}).(bool)
	return enabled
}

// observationQueueAuthority returns a bootstrap witness only for a complete,
// exact first observation; ordinary partial writers do not get this exception.
func observationQueueAuthority(ctx context.Context, q HistoryQuery, project string, revision int64) ([]int64, error) {
	if integratedQueueAuthority(ctx) && revision == 0 {
		delivery, err := currentDeliveryMembership(ctx, q, project)
		if err != nil {
			return nil, err
		}
		if delivery != nil {
			return nil, historyInconsistent()
		}
		return retainedExecutionMembership(ctx, q, project)
	}
	return configuredExecutionMembership(ctx, q, project)
}

// retainedExecutionMembership returns nil only when no execution configuration
// exists. An explicit empty order still constitutes configured membership.
func retainedExecutionMembership(ctx context.Context, q HistoryQuery, project string) ([]int64, error) {
	var installed bool
	if err := q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM sqlite_schema WHERE name='review_execution_config' AND type='table')`).Scan(&installed); err != nil || !installed {
		return nil, err
	}
	var body sql.NullString
	err := q.QueryRowContext(ctx, `SELECT CASE WHEN typeof(body_json)='text' AND octet_length(body_json)<=? THEN body_json END
 FROM review_execution_config WHERE project_id=? ORDER BY revision DESC LIMIT 1`, 256<<10, project).Scan(&body)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var fields map[string]json.RawMessage
	if !body.Valid || strictjson.Validate([]byte(body.String)) != nil || json.Unmarshal([]byte(body.String), &fields) != nil {
		return nil, historyInconsistent()
	}
	queue := fields["queue"]
	var members []int64
	if json.Unmarshal(queue, &members) == nil && members != nil && validQueueMembership(members) {
		return members, nil
	}
	var version string
	if json.Unmarshal(queue, &version) != nil || len(version) != sha256.Size*2 {
		return nil, historyInconsistent()
	}
	if _, err := hex.DecodeString(version); err != nil {
		return nil, historyInconsistent()
	}
	var raw []byte
	err = q.QueryRowContext(ctx, `SELECT queue_json FROM review_queue_versions WHERE (project_id,id)=(?,?)`, project, version).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, historyInconsistent()
	}
	if err != nil {
		return nil, err
	}
	return decodeQueueMembership(version, raw)
}

// currentDeliveryMembership distinguishes an absent workspace from an existing
// one with an absent or invalid membership link.
func currentDeliveryMembership(ctx context.Context, q HistoryQuery, project string) ([]int64, error) {
	var snapshot string
	err := q.QueryRowContext(ctx, `SELECT snapshot_id FROM review_workspace WHERE project_id=?`, project).Scan(&snapshot)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if snapshot == "" {
		return nil, historyInconsistent()
	}
	return snapshotExecutionMembership(ctx, q, project, snapshot)
}

// configuredExecutionMembership permits standalone edits only on true absence
// of execution configuration, not when retained authorities disagree.
func configuredExecutionMembership(ctx context.Context, q HistoryQuery, project string) ([]int64, error) {
	if !integratedQueueAuthority(ctx) {
		return legacyConfiguredExecutionMembership(ctx, q, project)
	}
	configured, err := retainedExecutionMembership(ctx, q, project)
	if err != nil {
		return nil, err
	}
	delivery, err := currentDeliveryMembership(ctx, q, project)
	if err != nil || configured == nil {
		return nil, err
	}
	if delivery == nil || !slices.Equal(configured, delivery) {
		return nil, historyInconsistent()
	}
	return configured, nil
}

// CheckUnchangedExecutionMembership verifies that a no-op receipt describes
// the current Delivery order in the same transaction as the execution read.
func CheckUnchangedExecutionMembership(ctx context.Context, tx *sql.Tx, project string, expected []int64) error {
	delivery, err := currentDeliveryMembership(ctx, tx, project)
	if err != nil {
		return err
	}
	if delivery == nil || !slices.Equal(delivery, expected) {
		return historyInconsistent()
	}
	return nil
}

// CheckExecutionMembershipWrite verifies the prior Delivery authority before
// the caller changes its execution configuration in the same transaction.
func CheckExecutionMembershipWrite(ctx context.Context, tx *sql.Tx, project string, previous, next []int64, configured bool) error {
	delivery, err := currentDeliveryMembership(ctx, tx, project)
	if err != nil {
		return err
	}
	if configured {
		if delivery == nil && !slices.Equal(previous, next) || delivery != nil && !slices.Equal(previous, delivery) {
			return historyInconsistent()
		}
	} else if len(delivery) != 0 && !slices.Equal(next, delivery) {
		return core.Fail("execution_queue_adoption_required", "First execution configuration must preserve the current Delivery queue and order.", 409)
	}
	return nil
}

func executionOwnsQueue() error {
	return core.Fail("execution_queue_membership_required", "Use execution queue operations to change this project's enrolled PRs or their order.", 409)
}

// ValidateDeliverySnapshotLinks requires a selection for every retained
// snapshot. A missing link cannot represent a report-only or empty queue.
func ValidateDeliverySnapshotLinks(ctx context.Context, q HistoryQuery) error {
	var missing bool
	err := q.QueryRowContext(ctx, `SELECT EXISTS(
 SELECT 1 FROM review_snapshots s WHERE NOT EXISTS(
 SELECT 1 FROM review_queue_snapshots qs
 JOIN review_queue_versions qv ON (qv.project_id,qv.id)=(qs.project_id,qs.queue_version)
 WHERE (qs.project_id,qs.snapshot_id)=(s.project_id,s.snapshot_id)))`).Scan(&missing)
	if err == nil && missing {
		return ErrQueueMembershipInconsistent
	}
	return err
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

// ValidateCurrentQueueOrder checks shared authority only for projects with both
// a current Delivery snapshot and an execution configuration. Historical
// configurations may legitimately refer to a different order.
func ValidateCurrentQueueOrder(ctx context.Context, q HistoryQuery) error {
	rows, err := q.QueryContext(ctx, `SELECT c.project_id,
 CASE WHEN typeof(c.body_json)='text' AND octet_length(c.body_json)<=? THEN c.body_json END,
 qs.queue_version, qv.queue_json
 FROM review_workspace w
 JOIN review_execution_config c ON c.project_id=w.project_id AND c.revision=(
   SELECT max(latest.revision) FROM review_execution_config latest WHERE latest.project_id=w.project_id)
 JOIN review_queue_snapshots qs ON (qs.project_id,qs.snapshot_id)=(w.project_id,w.snapshot_id)
 JOIN review_queue_versions qv ON (qv.project_id,qv.id)=(qs.project_id,qs.queue_version)`, 256<<10)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var project, currentVersion string
		var body sql.NullString
		var currentQueue []byte
		if err := rows.Scan(&project, &body, &currentVersion, &currentQueue); err != nil {
			return err
		}
		var fields map[string]json.RawMessage
		if !body.Valid || strictjson.Validate([]byte(body.String)) != nil || json.Unmarshal([]byte(body.String), &fields) != nil {
			return ErrQueueMembershipInconsistent
		}
		queue := fields["queue"]
		var version string
		var configured, current []int64
		if json.Unmarshal(queue, &version) == nil {
			// Membership inventory has already validated every version and
			// reference. The usual exact reference needs no queue expansion.
			if version == currentVersion {
				continue
			}
			var stored []byte
			err := q.QueryRowContext(ctx, `SELECT queue_json FROM review_queue_versions WHERE (project_id,id)=(?,?)`, project, version).Scan(&stored)
			if errors.Is(err, sql.ErrNoRows) {
				return ErrQueueMembershipInconsistent
			}
			if err != nil {
				return err
			}
			queue = stored
		}
		if json.Unmarshal(queue, &configured) != nil || configured == nil ||
			json.Unmarshal(currentQueue, &current) != nil || !slices.Equal(configured, current) {
			return ErrQueueMembershipInconsistent
		}
	}
	return rows.Err()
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
