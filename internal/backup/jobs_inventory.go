package backup

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/jobs"
)

// Bind schema-eight keys, checks, sequence allocation and indexes to the job
// owner's exact DDL. Older bundles are inspected at their retained version.
func validateUnifiedJobProgressPhysicalSchema(ctx context.Context, db sqlReader, retentionIndex bool) error {
	mismatch := func() error {
		if ctx.Err() != nil {
			return unavailable()
		}
		return invalid()
	}

	expected := map[string]physicalSchemaObject{}
	definitions := jobs.ProgressSchemaSQL()
	if retentionIndex {
		definitions = append(definitions, jobs.ProgressRetentionIndexSQL)
	}
	for _, definition := range definitions {
		fields := strings.Fields(definition)
		if len(fields) < 4 || fields[0] != "CREATE" {
			return mismatch()
		}
		var kind, name string
		switch fields[1] {
		case "TABLE":
			kind, name = "table", strings.SplitN(fields[2], "(", 2)[0]
		case "INDEX":
			kind, name = "index", fields[2]
		default:
			return mismatch()
		}
		if _, duplicate := expected[name]; duplicate {
			return mismatch()
		}
		expected[name] = physicalSchemaObject{kind, historyDefinitionSQL(definition)}
	}
	if len(expected) != len(definitions) {
		return mismatch()
	}
	return validateNamedPhysicalSchemaObjectsWithLimit(ctx, db, expected, []string{"job_progress", "job_progress_history"}, 8192, false, jobsInventoryReadError)
}

// Jobs v10 owns exactly this index. Earlier layouts are inspected and
// restored unchanged, without installing the index during backup operations.
func validateJobsWorkerStatusIndex(ctx context.Context, db sqlReader, version int) error {
	var table, kind string
	var definition sql.NullString
	err := db.QueryRowContext(ctx, `SELECT tbl_name,type,CASE WHEN length(CAST(sql AS BLOB))<=4096 THEN sql END FROM sqlite_schema WHERE name='jobs_project_worker_status_order'`).Scan(&table, &kind, &definition)
	if ctx.Err() != nil {
		return unavailable()
	}
	if errors.Is(err, sql.ErrNoRows) {
		if version < 10 {
			return nil
		}
		return invalid()
	}
	if err != nil {
		return jobsInventoryReadError(ctx, err)
	}
	if version < 10 || table != "jobs" || kind != "index" || !definition.Valid || historyDefinitionSQL(definition.String) != historyDefinitionSQL(jobs.WorkerStatusIndexSQL) {
		return invalid()
	}
	return nil
}

func summaryIdentity(value string) bool {
	return value != "" && len(value) <= 128 && utf8.ValidString(value) && value != "." && value != ".." && !strings.ContainsAny(value, "/\\%?#") && strings.IndexFunc(value, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) < 0
}
func validRetainedSummary(title, body string) bool {
	if title == "" && body == "" {
		return true
	}
	if strings.TrimSpace(title) == "" || strings.TrimSpace(body) == "" || len(title) > 240 || len(body) > 2000 || !utf8.ValidString(title) || !utf8.ValidString(body) {
		return false
	}
	if strings.IndexFunc(title, unicode.IsControl) >= 0 {
		return false
	}
	for _, r := range body {
		if r < 0x20 && r != '\t' && r != '\r' && r != '\n' || r == 0x7f {
			return false
		}
	}
	return true
}

// SQL bounds each field before scanning so resealed oversized SQLite values
// never allocate unbounded Go strings. Allow for UTF-16 storage while keeping
// decoded limits in Go. Use the authoritative project's row identity for
// grouping without scanning its opaque text; a missing project fails Scan.
// Stream indexed history, one job at a time.
const boundedSummaryColumns = `(SELECT p._rowid_ FROM projects p WHERE p.id=s.project_id),
 CASE WHEN typeof(job_id)='text' AND octet_length(job_id)<=128*octet_length('a') THEN job_id END,
 CASE WHEN typeof(revision)='integer' THEN revision END,
 CASE WHEN typeof(job_revision)='integer' THEN job_revision END,
 CASE WHEN typeof(title)='text' AND octet_length(title)<=240*octet_length('a') THEN title END,
 CASE WHEN typeof(body)='text' AND octet_length(body)<=2000*octet_length('a') THEN body END,
 CASE WHEN typeof(actor_id)='text' AND octet_length(actor_id)<=128*octet_length('a') THEN actor_id END,
 CASE WHEN typeof(worker_id)='text' AND octet_length(worker_id)<=128*octet_length('a') THEN worker_id END,
 CASE WHEN typeof(created_at)='text' AND octet_length(created_at)<=64*octet_length('a') THEN created_at END`

type retainedSummary struct {
	project, revision, jobRevision      int64
	job                                 string
	title, body, actor, worker, created string
}

func validateJobSummaryRows(ctx context.Context, db sqlReader) error {
	// Current rows must equal every retained field of their latest revision.
	var bad int
	err := db.QueryRowContext(ctx, `SELECT 1 FROM job_summaries c WHERE NOT EXISTS(SELECT 1 FROM job_summary_history h WHERE h.project_id=c.project_id AND h.job_id=c.job_id AND h.revision=c.revision AND h.job_revision=c.job_revision AND h.title=c.title AND h.body=c.body AND h.actor_id=c.actor_id AND h.worker_id=c.worker_id AND h.created_at=c.created_at) OR EXISTS(SELECT 1 FROM job_summary_history h WHERE h.project_id=c.project_id AND h.job_id=c.job_id AND h.revision>c.revision) LIMIT 1`).Scan(&bad)
	if err == nil {
		return invalid()
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	// A historical source revision may have aged out of the job archive. Its
	// owning job and valid source revision range must still hold.
	err = db.QueryRowContext(ctx, `SELECT 1 FROM job_summary_history h WHERE NOT EXISTS(SELECT 1 FROM job_summaries c WHERE c.project_id=h.project_id AND c.job_id=h.job_id) OR NOT EXISTS(SELECT 1 FROM jobs j WHERE j.project_id=h.project_id AND j.id=h.job_id AND j.revision>=h.job_revision) LIMIT 1`).Scan(&bad)
	if err == nil {
		return invalid()
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	for _, table := range []string{"job_summaries", "job_summary_history"} {
		rows, err := db.QueryContext(ctx, `SELECT `+boundedSummaryColumns+` FROM `+table+` s ORDER BY s.project_id,s.job_id,s.revision`)
		if err != nil {
			return err
		}
		var previous retainedSummary
		for rows.Next() {
			var project, revision, jobRevision sql.NullInt64
			var job, title, body, actor, worker, created sql.NullString
			if err := rows.Scan(&project, &job, &revision, &jobRevision, &title, &body, &actor, &worker, &created); err != nil {
				rows.Close()
				return err
			}
			if !project.Valid || !job.Valid || !revision.Valid || !jobRevision.Valid || !title.Valid || !body.Valid || !actor.Valid || !worker.Valid || !created.Valid {
				rows.Close()
				return invalid()
			}
			row := retainedSummary{project: project.Int64, revision: revision.Int64, jobRevision: jobRevision.Int64, job: job.String,
				title: title.String, body: body.String, actor: actor.String, worker: worker.String, created: created.String}
			if !summaryIdentity(row.job) || row.revision < 1 || row.jobRevision < 1 || !validRetainedSummary(row.title, row.body) || !summaryIdentity(row.actor) || !jobs.ValidSummaryWorkerID(row.worker) {
				rows.Close()
				return invalid()
			}
			at, err := time.Parse(time.RFC3339Nano, row.created)
			if err != nil || at.IsZero() || len(row.created) > 64 {
				rows.Close()
				return invalid()
			}
			if table == "job_summary_history" {
				if previous.project == row.project && previous.job == row.job {
					if row.revision <= previous.revision {
						rows.Close()
						return invalid()
					}
				} else if row.revision != 1 {
					rows.Close()
					return invalid()
				}
			}
			previous = row
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return err
		}
	}
	return nil
}

func validateJobsOwnedSchema(ctx context.Context, db sqlReader, versions map[string]int) error {
	version := versions["jobs"]
	retention := versions[jobs.ProgressRetentionDomain]
	assignment := versions[jobs.AssignmentProvenanceDomain]
	audit := versions[jobs.TypedWaitAuditDomain]
	changes := versions[jobs.JobChangesDomain]
	if version != 0 && (version != jobs.SchemaVersion || retention != 1 || assignment != 1) ||
		version == 0 && (retention != 0 || assignment != 0 || audit != 0 || changes != 0) {
		return invalid()
	}
	if version == 0 {
		if err := jobs.ValidateUninstalledJobsSchema(ctx, db); err != nil {
			return jobsInventoryReadError(ctx, err)
		}
		if err := validateDomainPhysicalSchemaMode(ctx, db, false, []string{jobs.ProgressRetentionIndexSQL}, false, jobsInventoryReadError); err != nil {
			return err
		}
	} else {
		if err := jobs.ValidateCurrentJobsSchema(ctx, db); err != nil {
			return validatedSchemaTransactionError(ctx, db, err)
		}
		if err := validateUnifiedJobProgressPhysicalSchema(ctx, db, true); err != nil {
			return err
		}
	}
	if assignment > 0 {
		if err := validateJobAssignmentPhysicalSchema(ctx, db); err != nil {
			return err
		}
	} else if err := validateDomainPhysicalSchemaMode(ctx, db, false, jobs.AssignmentProvenanceSchemaSQL(), false, jobsInventoryReadError, "job_assignment_cutover", "job_assignment_provenance"); err != nil {
		return err
	}
	if err := validateDomainPhysicalSchemaMode(ctx, db, audit > 0, jobs.TypedWaitAuditSchemaSQL(), false,
		jobsInventoryReadError, jobs.TypedWaitAuditTable); err != nil {
		return err
	}
	if err := validateDomainPhysicalSchemaMode(ctx, db, changes > 0, jobs.JobChangesSchemaSQL(), false, jobsInventoryReadError, "job_change_entries"); err != nil {
		return err
	}
	return validateJobsWorkerStatusIndex(ctx, db, version)
}

func validateJobAssignmentPhysicalSchema(ctx context.Context, db sqlReader) error {
	if err := validateDomainPhysicalSchemaMode(ctx, db, true, jobs.AssignmentProvenanceSchemaSQL(), false, jobsInventoryReadError, "job_assignment_cutover", "job_assignment_provenance"); err != nil {
		return err
	}
	if err := jobs.ValidateAssignmentProvenanceLayoutForBackup(ctx, db); err != nil {
		return jobsInventoryReadError(ctx, err)
	}
	return nil
}

// The jobs validators report proven data mismatches with typed errors; raw
// errors mean SQLite did not complete the verification. Do not tell an
// operator the backup is invalid when that read never finished.
func jobsInventoryReadError(ctx context.Context, err error) error {
	if contextErr := checkContext(ctx); contextErr != nil {
		return contextErr
	}
	var failure *core.Error
	if errors.As(err, &failure) && (failure.Code == "backup_invalid" || failure.Code == "schema_invalid" || failure.Code == "storage_unavailable") {
		return invalid()
	}
	return unavailable()
}

func validateJobsOwnedRows(ctx context.Context, tx *sql.Tx, versions map[string]int) error {
	if versions["jobs"] != 0 {
		if err := jobs.ValidateHistorySnapshot(ctx, tx); err != nil {
			return jobsInventoryReadError(ctx, err)
		}
		if err := validateJobSummaryRows(ctx, tx); err != nil {
			return jobsInventoryReadError(ctx, err)
		}
		if err := jobs.ValidateProgressSnapshot(ctx, tx); err != nil {
			return jobsInventoryReadError(ctx, err)
		}
		if err := jobs.ValidateBlockersSnapshot(ctx, tx); err != nil {
			return jobsInventoryReadError(ctx, err)
		}
	}
	if versions[jobs.AssignmentProvenanceDomain] > 0 {
		boundary, err := core.ReadAssignmentEventBoundary(ctx, tx)
		if err == nil {
			err = boundary.ValidatePostCutoverAssignmentEvents(ctx, tx)
		}
		if err != nil {
			return jobsInventoryReadError(ctx, err)
		}
	}
	if versions[jobs.JobChangesDomain] > 0 {
		if err := validateJobChangeEntries(ctx, tx); err != nil {
			return err
		}
	}
	if err := jobs.ValidateTypedWaitAuditSnapshot(ctx, tx, versions[jobs.TypedWaitAuditDomain] > 0); err != nil {
		return jobsInventoryReadError(ctx, err)
	}
	return nil
}

// The exact endpoint and adjacent predecessor checks use the history primary key.
// An immediately preceding same title disproves even an absent first source,
// because no clear can occur between consecutive revisions. Aggregate the
// latest retained title and clear revisions once rather than rescanning
// each job's history range for every durable change entry. A surviving active
// first revision also proves no clear after it, even across a retention gap.
// Require every retained title in that proven active suffix to have a durable
// entry covering its retained interval, without treating pruned endpoints as
// missing or assuming the newest retained body is the actual newest body.
const jobChangeEntryHistoryConsistency = `WITH oldest AS MATERIALIZED (
 SELECT project_id,job_id,min(first_revision) AS revision
 FROM job_change_entries GROUP BY project_id,job_id
), latest AS MATERIALIZED (
 SELECT h.project_id,h.job_id,h.title,max(h.revision) AS revision,
 min(CASE WHEN h.revision>=o.revision THEN h.revision END) AS first_proven
 FROM job_summary_history h
 LEFT JOIN oldest o ON o.project_id=h.project_id AND o.job_id=h.job_id
 LEFT JOIN job_summaries c ON c.project_id=h.project_id AND c.job_id=h.job_id
 WHERE h.title<>'' OR h.revision<=c.revision
 GROUP BY h.project_id,h.job_id,h.title
)
SELECT 1 FROM job_change_entries e
 LEFT JOIN job_summaries c ON c.project_id=e.project_id AND c.job_id=e.job_id
 LEFT JOIN job_summary_history first ON first.project_id=e.project_id AND first.job_id=e.job_id AND first.revision=e.first_revision
 LEFT JOIN job_summary_history predecessor ON predecessor.project_id=e.project_id AND predecessor.job_id=e.job_id AND predecessor.revision=e.first_revision-1
 LEFT JOIN job_summary_history last ON last.project_id=e.project_id AND last.job_id=e.job_id AND last.revision=e.last_revision
 LEFT JOIN latest corrected ON corrected.project_id=e.project_id AND corrected.job_id=e.job_id AND corrected.title=e.title
 LEFT JOIN latest cleared ON cleared.project_id=e.project_id AND cleared.job_id=e.job_id AND cleared.title=''
 WHERE c.job_id IS NULL OR e.last_revision>c.revision
 OR first.title<>e.title OR first.created_at<>e.original_at
 OR predecessor.title=e.title
 OR last.title<>e.title OR last.body<>e.body
 OR corrected.revision>e.last_revision OR corrected.first_proven<e.first_revision
 OR cleared.revision>=e.first_revision
UNION ALL
SELECT 1 FROM latest l
 LEFT JOIN job_change_entries e ON e.project_id=l.project_id AND e.job_id=l.job_id AND e.title=l.title
 WHERE l.title<>'' AND l.first_proven IS NOT NULL
 AND (e.title IS NULL OR e.first_revision>l.first_proven OR e.last_revision<l.revision)
 LIMIT 1`

// An older contiguous retained segment can disprove a claimed first source
// even when a later retention gap has excluded it from the terminal suffix.
// A gap or clear starts a new segment; no first-source assertion crosses it.
// Scan history once for all entries, not a history range for each title.
const jobChangeEntryFirstSourceConsistency = `WITH ordered AS (
 SELECT project_id,job_id,revision,title,lag(revision,1,0) OVER(PARTITION BY project_id,job_id ORDER BY revision) AS previous
 FROM job_summary_history
), segments AS (
 SELECT project_id,job_id,revision,title,
 max(CASE WHEN revision<>previous+1 OR title='' THEN revision ELSE 1 END)
 OVER(PARTITION BY project_id,job_id ORDER BY revision ROWS UNBOUNDED PRECEDING) AS segment
 FROM ordered
), firsts AS (
 SELECT project_id,job_id,revision,title,min(revision)
 OVER(PARTITION BY project_id,job_id,segment,title) AS first_proven
 FROM segments WHERE title<>''
)
SELECT 1 FROM firsts f JOIN job_change_entries e
 ON e.project_id=f.project_id AND e.job_id=f.job_id AND e.title=f.title AND e.first_revision=f.revision
 WHERE f.first_proven<e.first_revision
 LIMIT 1`

func validateJobChangeEntries(ctx context.Context, db sqlReader) error {
	var bad int
	err := db.QueryRowContext(ctx, `SELECT 1 FROM job_summaries c WHERE
 (c.title='' AND EXISTS(SELECT 1 FROM job_change_entries e WHERE e.project_id=c.project_id AND e.job_id=c.job_id))
 OR (c.title<>'' AND NOT EXISTS(SELECT 1 FROM job_change_entries e WHERE e.project_id=c.project_id AND e.job_id=c.job_id AND e.title=c.title AND e.body=c.body AND e.last_revision=c.revision))
LIMIT 1`).Scan(&bad)
	if err == nil {
		return invalid()
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return jobsInventoryReadError(ctx, err)
	}

	// The contiguous terminal history suffix (after any retained clear) proves
	// every distinct active title in that suffix. Older retained rows across
	// a gap might have been withdrawn, while durable entries whose history
	// was pruned may still legitimately be active. Require the proven subset,
	// never reconstruct or compare the entire projection to pruned history.
	err = db.QueryRowContext(ctx, `WITH ordered AS (
 SELECT project_id,job_id,revision,title,lag(revision,1,0) OVER(PARTITION BY project_id,job_id ORDER BY revision) AS previous
 FROM job_summary_history
), frontier AS (
 SELECT project_id,job_id,
 max(CASE WHEN revision<>previous+1 THEN revision ELSE 1 END) AS start_revision,
 max(CASE WHEN title='' THEN revision ELSE 0 END) AS clear_revision
 FROM ordered GROUP BY project_id,job_id
), active AS (
 SELECT h.project_id,h.job_id,h.title,min(h.revision) AS first_proven,max(h.revision) AS last_proven
 FROM job_summary_history h JOIN frontier f USING(project_id,job_id)
 WHERE h.revision>=f.start_revision AND h.revision>f.clear_revision AND h.title<>''
 GROUP BY h.project_id,h.job_id,h.title
)
SELECT 1 FROM active a JOIN job_summary_history h
 ON h.project_id=a.project_id AND h.job_id=a.job_id AND h.revision=a.last_proven
 WHERE NOT EXISTS(SELECT 1 FROM job_change_entries e
 WHERE e.project_id=a.project_id AND e.job_id=a.job_id AND e.title=a.title
 AND e.first_revision<=a.first_proven AND e.last_revision=a.last_proven AND e.body=h.body)
LIMIT 1`).Scan(&bad)
	if err == nil {
		return invalid()
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return jobsInventoryReadError(ctx, err)
	}
	err = db.QueryRowContext(ctx, jobChangeEntryHistoryConsistency).Scan(&bad)
	if err == nil {
		return invalid()
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return jobsInventoryReadError(ctx, err)
	}
	// A summary revision names exactly one title, even if its source row
	// has been pruned. Group the two durable endpoints per entry, allowing
	// one title's first and last endpoints to coincide but never two titles.
	err = db.QueryRowContext(ctx, `SELECT 1 FROM (
 SELECT project_id,job_id,title,first_revision AS revision FROM job_change_entries
 UNION ALL
 SELECT project_id,job_id,title,last_revision AS revision FROM job_change_entries
) GROUP BY project_id,job_id,revision HAVING min(title)<>max(title) LIMIT 1`).Scan(&bad)
	if err == nil {
		return invalid()
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return jobsInventoryReadError(ctx, err)
	}
	err = db.QueryRowContext(ctx, jobChangeEntryFirstSourceConsistency).Scan(&bad)
	if err == nil {
		return invalid()
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return jobsInventoryReadError(ctx, err)
	}
	err = db.QueryRowContext(ctx, `SELECT 1 FROM job_change_entries GROUP BY project_id,job_id
 HAVING min(at_is_latest_possible_start)<>max(at_is_latest_possible_start) LIMIT 1`).Scan(&bad)
	if err == nil {
		return invalid()
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return jobsInventoryReadError(ctx, err)
	}
	rows, err := db.QueryContext(ctx, `SELECT
 CASE WHEN typeof(job_id)='text' AND octet_length(job_id)<=128*octet_length('a') THEN job_id END,
 CASE WHEN typeof(title)='text' AND octet_length(title)<=240*octet_length('a') THEN title END,
 CASE WHEN typeof(body)='text' AND octet_length(body)<=2000*octet_length('a') THEN body END,
 CASE WHEN typeof(original_at)='text' AND octet_length(original_at)<=64*octet_length('a') THEN original_at END,
 CASE WHEN typeof(first_revision)='integer' THEN first_revision END,
 CASE WHEN typeof(last_revision)='integer' THEN last_revision END,
 CASE WHEN typeof(at_is_latest_possible_start)='integer' THEN at_is_latest_possible_start END
 FROM job_change_entries`)
	if err != nil {
		return jobsInventoryReadError(ctx, err)
	}
	defer rows.Close()
	for rows.Next() {
		var job, title, body, at sql.NullString
		var first, last, uncertain sql.NullInt64
		if err := rows.Scan(&job, &title, &body, &at, &first, &last, &uncertain); err != nil {
			return jobsInventoryReadError(ctx, err)
		}
		if !job.Valid || !title.Valid || !body.Valid || !at.Valid || !first.Valid || !last.Valid || !uncertain.Valid || !summaryIdentity(job.String) || title.String == "" || !validRetainedSummary(title.String, body.String) || first.Int64 < 1 || last.Int64 < first.Int64 || (uncertain.Int64 != 0 && uncertain.Int64 != 1) {
			return invalid()
		}
		date, err := time.Parse(time.RFC3339Nano, at.String)
		if err != nil || date.IsZero() || len(at.String) > 64 {
			return invalid()
		}
	}
	if err := rows.Err(); err != nil {
		return jobsInventoryReadError(ctx, err)
	}
	return nil
}
