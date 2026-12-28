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

func validateSharedProjectRows(ctx context.Context, db sqlReader) error {
	if err := validateProjectHandleRows(ctx, db); err != nil {
		return err
	}
	return validateJobSummaryRows(ctx, db)
}

func validateProjectHandleRows(ctx context.Context, db sqlReader) error {
	var bad int
	err := db.QueryRowContext(ctx, `SELECT 1 FROM projects p LEFT JOIN project_handles h ON h.project_id=p.id WHERE h.project_id IS NULL LIMIT 1`).Scan(&bad)
	if !errors.Is(err, sql.ErrNoRows) {
		return snapshotReadError(ctx, db, err, invalid())
	}
	rows, err := db.QueryContext(ctx, `SELECT CASE WHEN typeof(h.project_id)='text' AND EXISTS(SELECT 1 FROM projects p WHERE p.id=h.project_id) THEN 1 END,CASE WHEN typeof(h.handle)='text' AND length(CAST(h.handle AS BLOB))<=63 THEN h.handle END FROM project_handles h`)
	if err != nil {
		return snapshotReadError(ctx, db, err, invalid())
	}
	for rows.Next() {
		var projectExists int
		var handle string
		if err := rows.Scan(&projectExists, &handle); err != nil {
			rows.Close()
			return snapshotReadError(ctx, db, err, invalid())
		}
		if projectExists != 1 || !core.ValidProjectHandle(handle) {
			rows.Close()
			return invalid()
		}
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return snapshotReadError(ctx, db, err, invalid())
	}
	err = db.QueryRowContext(ctx, `SELECT 1 FROM project_handles h JOIN projects p ON p.id=h.handle WHERE p.id<>h.project_id LIMIT 1`).Scan(&bad)
	if !errors.Is(err, sql.ErrNoRows) {
		return snapshotReadError(ctx, db, err, invalid())
	}
	// The DDL's unique BINARY key prevents duplicate handles. Its relation to a
	// separately published slug is also part of the shared address namespace.
	err = db.QueryRowContext(ctx, `SELECT 1 FROM project_handles h JOIN project_publications p ON p.slug=h.handle WHERE p.project_id<>h.project_id LIMIT 1`).Scan(&bad)
	if !errors.Is(err, sql.ErrNoRows) {
		return snapshotReadError(ctx, db, err, invalid())
	}
	return nil
}

// Keep the owning jobs' accepted identifier/text/time semantics; do not repair
// source strings or require clocks to move monotonically between revisions.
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
// never allocate unbounded Go strings. Group by the authoritative stored
// project row identity; a missing project fails the nonnullable scan.
// Stream indexed history, one job at a time.
const boundedSummaryColumns = `(SELECT p._rowid_ FROM projects p WHERE p.id=s.project_id),
 CASE WHEN typeof(job_id)='text' AND length(CAST(job_id AS BLOB))<=128 THEN job_id END,
 CASE WHEN typeof(revision)='integer' THEN revision END,
 CASE WHEN typeof(job_revision)='integer' THEN job_revision END,
 CASE WHEN typeof(title)='text' AND length(CAST(title AS BLOB))<=240 THEN title END,
 CASE WHEN typeof(body)='text' AND length(CAST(body AS BLOB))<=2000 THEN body END,
 CASE WHEN typeof(actor_id)='text' AND length(CAST(actor_id AS BLOB))<=128 THEN actor_id END,
 CASE WHEN typeof(worker_id)='text' AND length(CAST(worker_id AS BLOB))<=128 THEN worker_id END,
 CASE WHEN typeof(created_at)='text' AND length(CAST(created_at AS BLOB))<=64 THEN created_at END`

type retainedSummary struct {
	project, revision, jobRevision      int64
	job                                 string
	title, body, actor, worker, created string
}

func validateJobSummaryRows(ctx context.Context, db sqlReader) error {
	// Current rows must equal every retained field of their latest revision.
	var bad int
	err := db.QueryRowContext(ctx, `SELECT 1 FROM job_summaries c WHERE NOT EXISTS(SELECT 1 FROM job_summary_history h WHERE h.project_id=c.project_id AND h.job_id=c.job_id AND h.revision=c.revision AND h.job_revision=c.job_revision AND h.title=c.title AND h.body=c.body AND h.actor_id=c.actor_id AND h.worker_id=c.worker_id AND h.created_at=c.created_at) OR EXISTS(SELECT 1 FROM job_summary_history h WHERE h.project_id=c.project_id AND h.job_id=c.job_id AND h.revision>c.revision) LIMIT 1`).Scan(&bad)
	if !errors.Is(err, sql.ErrNoRows) {
		return snapshotReadError(ctx, db, err, invalid())
	}
	// A historical source revision may have aged out of the job archive. Its
	// owning job and valid source revision range must still hold.
	err = db.QueryRowContext(ctx, `SELECT 1 FROM job_summary_history h WHERE NOT EXISTS(SELECT 1 FROM job_summaries c WHERE c.project_id=h.project_id AND c.job_id=h.job_id) OR NOT EXISTS(SELECT 1 FROM jobs j WHERE j.project_id=h.project_id AND j.id=h.job_id AND j.revision>=h.job_revision) LIMIT 1`).Scan(&bad)
	if !errors.Is(err, sql.ErrNoRows) {
		return snapshotReadError(ctx, db, err, invalid())
	}
	for _, table := range []string{"job_summaries", "job_summary_history"} {
		rows, err := db.QueryContext(ctx, `SELECT `+boundedSummaryColumns+` FROM `+table+` s ORDER BY s.project_id,s.job_id,s.revision`)
		if err != nil {
			return snapshotReadError(ctx, db, err, invalid())
		}
		var previous retainedSummary
		for rows.Next() {
			var row retainedSummary
			if err := rows.Scan(&row.project, &row.job, &row.revision, &row.jobRevision, &row.title, &row.body, &row.actor, &row.worker, &row.created); err != nil {
				rows.Close()
				return snapshotReadError(ctx, db, err, invalid())
			}
			if !summaryIdentity(row.job) || row.revision < 1 || row.jobRevision < 1 || !validRetainedSummary(row.title, row.body) || !summaryIdentity(row.actor) || !jobs.ValidSummaryWorkerID(row.worker) {
				rows.Close()
				return invalid()
			}
			at, err := time.Parse(time.RFC3339Nano, row.created)
			if err != nil || at.IsZero() {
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
			return snapshotReadError(ctx, db, err, invalid())
		}
	}
	// The active change projection can intentionally outlive its source
	// revisions. Validate current ownership, and compare exact retained
	// source evidence wherever it still exists, without pinning history.
	if err := validateJobChangeEntries(ctx, db); err != nil {
		return err
	}
	return nil
}

func validateJobChangeEntries(ctx context.Context, db sqlReader) error {
	var bad int
	err := db.QueryRowContext(ctx, `SELECT 1 FROM job_summaries c WHERE
 (c.title='' AND EXISTS(SELECT 1 FROM job_change_entries e WHERE e.project_id=c.project_id AND e.job_id=c.job_id))
 OR (c.title<>'' AND NOT EXISTS(SELECT 1 FROM job_change_entries e WHERE e.project_id=c.project_id AND e.job_id=c.job_id AND e.title=c.title AND e.body=c.body AND e.last_revision=c.revision))
LIMIT 1`).Scan(&bad)
	if !errors.Is(err, sql.ErrNoRows) {
		return snapshotReadError(ctx, db, err, invalid())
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
	if !errors.Is(err, sql.ErrNoRows) {
		return snapshotReadError(ctx, db, err, invalid())
	}
	err = db.QueryRowContext(ctx, jobChangeEntryHistoryConsistency).Scan(&bad)
	if !errors.Is(err, sql.ErrNoRows) {
		return snapshotReadError(ctx, db, err, invalid())
	}
	// A summary revision names exactly one title, even if its source row
	// has been pruned. Group the two durable endpoints per entry, allowing
	// one title's first and last endpoints to coincide but never two titles.
	err = db.QueryRowContext(ctx, `SELECT 1 FROM (
 SELECT project_id,job_id,title,first_revision AS revision FROM job_change_entries
 UNION ALL
 SELECT project_id,job_id,title,last_revision AS revision FROM job_change_entries
) GROUP BY project_id,job_id,revision HAVING min(title)<>max(title) LIMIT 1`).Scan(&bad)
	if !errors.Is(err, sql.ErrNoRows) {
		return snapshotReadError(ctx, db, err, invalid())
	}
	err = db.QueryRowContext(ctx, jobChangeEntryFirstSourceConsistency).Scan(&bad)
	if !errors.Is(err, sql.ErrNoRows) {
		return snapshotReadError(ctx, db, err, invalid())
	}
	err = db.QueryRowContext(ctx, `SELECT 1 FROM job_change_entries GROUP BY project_id,job_id
 HAVING min(at_is_latest_possible_start)<>max(at_is_latest_possible_start) LIMIT 1`).Scan(&bad)
	if !errors.Is(err, sql.ErrNoRows) {
		return snapshotReadError(ctx, db, err, invalid())
	}
	rows, err := db.QueryContext(ctx, `SELECT
 CASE WHEN typeof(job_id)='text' AND length(CAST(job_id AS BLOB))<=128 THEN job_id END,
 CASE WHEN typeof(title)='text' AND length(CAST(title AS BLOB))<=240 THEN title END,
 CASE WHEN typeof(body)='text' AND length(CAST(body AS BLOB))<=2000 THEN body END,
 CASE WHEN typeof(original_at)='text' AND length(CAST(original_at AS BLOB))<=64 THEN original_at END,
 CASE WHEN typeof(first_revision)='integer' THEN first_revision END,
 CASE WHEN typeof(last_revision)='integer' THEN last_revision END,
 CASE WHEN typeof(at_is_latest_possible_start)='integer' THEN at_is_latest_possible_start END
 FROM job_change_entries`)
	if err != nil {
		return snapshotReadError(ctx, db, err, invalid())
	}
	defer rows.Close()
	for rows.Next() {
		var job, title, body, at string
		var first, last, uncertain int64
		if err := rows.Scan(&job, &title, &body, &at, &first, &last, &uncertain); err != nil {
			rows.Close()
			return snapshotReadError(ctx, db, err, invalid())
		}
		if !summaryIdentity(job) || title == "" || !validRetainedSummary(title, body) || first < 1 || last < first || (uncertain != 0 && uncertain != 1) {
			return invalid()
		}
		date, err := time.Parse(time.RFC3339Nano, at)
		if err != nil || date.IsZero() {
			return invalid()
		}
	}
	if err := rows.Err(); err != nil {
		return snapshotReadError(ctx, db, err, invalid())
	}
	return nil
}

// The exact endpoint checks use the history primary key. Aggregate the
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
