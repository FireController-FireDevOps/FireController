package coordimport

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/jobs"
	"github.com/FireController-FireDevOps/FireController/internal/strictjson"
)

type SnapshotReader interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

// Put explicit BINARY collation on the cursor values so SQLite can seek the
// unadorned indexed columns as one range without changing the ordering.
const snapshotMappingPage = `
WHERE (project_id,source,source_key)>(? COLLATE BINARY,? COLLATE BINARY,? COLLATE BINARY)
ORDER BY project_id COLLATE BINARY,source COLLATE BINARY,source_key COLLATE BINARY LIMIT 25`

const snapshotJobMappingPageSQL = `SELECT
	CASE WHEN typeof(project_id)='text' AND length(CAST(project_id AS BLOB))<=128 THEN project_id END,
	CASE WHEN typeof(source)='text' AND length(CAST(source AS BLOB))<=200 THEN source END,
	CASE WHEN typeof(source_key)='text' AND length(CAST(source_key AS BLOB))<=200 THEN source_key END,
	CASE WHEN length(CAST(job_id AS BLOB))<=128 THEN job_id END,
	import_revision,
	CASE WHEN length(CAST(item_sha256 AS BLOB))=64 THEN item_sha256 END,
	CASE WHEN length(CAST(source_sha256 AS BLOB))=64 THEN source_sha256 END,
	CASE WHEN length(CAST(item_json AS BLOB))<=262144 THEN item_json END,
	CASE WHEN length(CAST(created_at AS BLOB))<=64 THEN created_at END
FROM coordination_import_records` + snapshotMappingPage

// ValidateSnapshot checks provenance and original native rows, not current
// equality: normal later edits must remain valid and must survive restore.
func ValidateSnapshot(ctx context.Context, db SnapshotReader) error {
	// Only a concrete caller-owned transaction can retain SQL programs.
	// Other SnapshotReader implementations keep the original path.
	if tx, ok := db.(*sql.Tx); ok {
		queries := newSnapshotQueries(tx)
		defer queries.close()
		db = queries
	}
	rows, err := db.QueryContext(ctx, `SELECT CASE WHEN length(CAST(project_id AS BLOB))<=128 THEN project_id END,revision FROM coordination_import_state`)
	if err != nil {
		return err
	}
	state := map[string]int64{}
	for rows.Next() {
		var project string
		var revision int64
		if err = rows.Scan(&project, &revision); err != nil {
			break
		}
		if revision < 1 {
			err = conflict()
			break
		}
		state[project] = revision
	}
	if err == nil {
		err = rows.Err()
	}
	rows.Close()
	if err != nil {
		return err
	}
	for project, head := range state {
		var count, maximum int64
		if err = db.QueryRowContext(ctx, `SELECT count(*),coalesce(max(revision),0) FROM coordination_import_batches WHERE project_id=?`, project).Scan(&count, &maximum); err != nil {
			return err
		}
		if count != head || maximum != head {
			return conflict()
		}
	}
	rows, err = db.QueryContext(ctx, `SELECT CASE WHEN length(CAST(project_id AS BLOB))<=128 THEN project_id END,revision,CASE WHEN length(CAST(source AS BLOB))<=200 THEN source END,CASE WHEN length(CAST(source_sha256 AS BLOB))=64 THEN source_sha256 END,CASE WHEN length(CAST(payload_sha256 AS BLOB))=64 THEN payload_sha256 END,CASE WHEN length(CAST(actor_id AS BLOB))<=128 THEN actor_id END,CASE WHEN length(CAST(worker_id AS BLOB))<=128 THEN worker_id END,CASE WHEN length(CAST(created_at AS BLOB))<=64 THEN created_at END FROM coordination_import_batches`)
	if err != nil {
		return err
	}
	for rows.Next() {
		var project, source, sourceHash, payloadHash, actor, worker, at string
		var revision int64
		if err = rows.Scan(&project, &revision, &source, &sourceHash, &payloadHash, &actor, &worker, &at); err != nil {
			break
		}
		parsed, e := time.Parse(time.RFC3339Nano, at)
		if state[project] < revision || revision < 1 || source == "" || len(source) > 200 || strings.TrimSpace(source) != source || !validHash(sourceHash) || !validHash(payloadHash) || actor == "" || worker == "" || e != nil || parsed.IsZero() {
			err = conflict()
			break
		}
	}
	if err == nil {
		err = rows.Err()
	}
	rows.Close()
	if err != nil {
		return err
	}
	// Every imported job was committed with its mapping. A mixed batch
	// can still have messages after losing the job's only provenance.
	var missingJob bool
	if err = db.QueryRowContext(ctx, `SELECT EXISTS(
		SELECT 1 FROM job_history h
		WHERE h.revision=1 AND h.actor_id='imported-history'
		AND NOT EXISTS(SELECT 1 FROM coordination_import_records m
			WHERE m.project_id=h.project_id AND m.job_id=h.job_id))`).Scan(&missingJob); err != nil {
		return err
	}
	if missingJob {
		return conflict()
	}
	// An empty project is never a real mapping owner, and the initial strict
	// cursor below would skip a record keyed ('','','').
	var emptyProject bool
	if err = db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM coordination_import_records WHERE project_id='' COLLATE BINARY)`).Scan(&emptyProject); err != nil {
		return err
	}
	if emptyProject {
		return conflict()
	}
	// Page provenance before nested original-row checks. Memory stays bounded
	// independently of retained import history, including on one SQL connection.
	type retained struct {
		project, source, key, id, hash, sourceHash, body, at string
		revision                                             int64
	}
	lastProject, lastSource, lastKey := "", "", ""
	for {
		rows, err = db.QueryContext(ctx, snapshotJobMappingPageSQL, lastProject, lastSource, lastKey)
		if err != nil {
			return err
		}
		items := make([]retained, 0, 25)
		for rows.Next() {
			var v retained
			if err = rows.Scan(&v.project, &v.source, &v.key, &v.id, &v.revision, &v.hash, &v.sourceHash, &v.body, &v.at); err != nil {
				break
			}
			items = append(items, v)
		}
		if err == nil {
			err = rows.Err()
		}
		rows.Close()
		if err != nil {
			return err
		}
		for _, v := range items {
			if state[v.project] < 1 || v.revision < 1 || !validHash(v.sourceHash) || digest([]byte(v.body)) != v.hash || resourceID(v.project, v.source, "job", "", v.key) != v.id {
				return conflict()
			}
			var item jobs.PreparedJob
			if strictjson.Decode([]byte(v.body), &item) != nil || item.SourceKey != v.key {
				return conflict()
			}
			normalized, e := jobs.NormalizePreparedJob(item)
			if e != nil {
				return e
			}
			body, _ := json.Marshal(normalized)
			if string(body) != v.body {
				return conflict()
			}
			ids := make([]string, len(item.Checkpoints))
			for i, cp := range item.Checkpoints {
				ids[i] = resourceID(v.project, v.source, "checkpoint", item.SourceKey, cp.SourceKey)
			}
			if err = jobs.ValidatePreparedSnapshot(ctx, db, v.project, v.id, item, ids); err != nil {
				return err
			}
			var original bool
			if err = db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM coordination_import_batches WHERE project_id=? AND revision=? AND source=? AND source_sha256=? AND created_at=?)`, v.project, v.revision, v.source, v.sourceHash, v.at).Scan(&original); err != nil {
				return err
			}
			if !original {
				return conflict()
			}
			lastProject, lastSource, lastKey = v.project, v.source, v.key
		}
		if len(items) < 25 {
			break
		}
	}
	if err := validateMessageSnapshot(ctx, db, state); err != nil {
		return err
	}
	// Every retained mapping has already been matched to its exact batch.
	// Count occupied groups once instead of scanning a project's mappings
	// from the beginning for each of its revisions.
	query := `SELECT project_id COLLATE BINARY,import_revision FROM coordination_import_records GROUP BY project_id COLLATE BINARY,import_revision`
	query += ` UNION SELECT project_id COLLATE BINARY,import_revision FROM coordination_import_messages GROUP BY project_id COLLATE BINARY,import_revision`
	var incomplete bool
	if err = db.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM coordination_import_batches)<>(SELECT count(*) FROM (`+query+`))`).Scan(&incomplete); err != nil {
		return err
	}
	if incomplete {
		return conflict()
	}
	// The preceding canonical row checks make the JSON array lengths safe to
	// aggregate. Live admission uses the same limits per source revision.
	if err = db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM coordination_import_records GROUP BY project_id COLLATE BINARY,import_revision HAVING count(*)>25 OR sum(json_array_length(item_json,'$.checkpoints'))>100)`).Scan(&incomplete); err != nil {
		return err
	}
	if incomplete {
		return conflict()
	}
	return nil
}
