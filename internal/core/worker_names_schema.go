package core

import (
	"context"
	"database/sql"
)

const workersV6Columns = `(project_id TEXT NOT NULL REFERENCES projects(id),id TEXT NOT NULL,name TEXT NOT NULL,PRIMARY KEY(project_id,id))`

// SQLite quotes the destination table name after an ALTER TABLE RENAME.
// Use the same spelling when creating a new database.
const workersV6Table = `CREATE TABLE "workers"` + workersV6Columns
const workersV6NameIndex = `CREATE INDEX workers_project_name ON workers(project_id,name)`
const presentationWorkerDisplayNameIndex = "workers_project_display_name"
const presentationWorkerDisplayNameIndexDefinition = presentationWorkerDisplayNameIndex + ` ON workers(project_id,lower(name),id)`
const workerDisplayOrderDomain = "worker_display_order"

// PresentationWorkerDisplayNameIndexSQL defines the worker display order shared by readers and backups.
const PresentationWorkerDisplayNameIndexSQL = `CREATE INDEX ` + presentationWorkerDisplayNameIndexDefinition

var workerDisplayOrderSchema = []SchemaObject{
	{Type: "index", Name: presentationWorkerDisplayNameIndex, Table: "workers", SQL: PresentationWorkerDisplayNameIndexSQL},
}

func (s *Store) ensureWorkerDisplayOrder(ctx context.Context) error {
	return s.EnsureCurrentSchemaWithInstall(ctx, workerDisplayOrderDomain, 1, workerDisplayOrderSchema,
		func(actual, expected string) bool { return actual == expected },
		func(ctx context.Context, conn *sql.Conn) error {
			// Presentation v3 already relies on this Core-owned stamp and index.
			// Installation is still inside the exclusive rollback boundary.
			version, err := readDomainSchemaVersion(ctx, conn, "schema:project_presentation", 3)
			if err != nil {
				return err
			}
			if version == 3 {
				return Fail("schema_invalid", "Installed Presentation requires the stamped worker display name index.", 500)
			}
			return nil
		}, nil)
}

// ValidateWorkerDisplayOrderIndex requires the exact index when present is
// true and an unoccupied reserved name otherwise.
func ValidateWorkerDisplayOrderIndex(ctx context.Context, q workerSchemaReader, present bool) error {
	var matching, exact int
	err := q.QueryRowContext(ctx, `SELECT count(*), coalesce(sum(
		CASE WHEN type='index' AND name=? AND tbl_name='workers'
			AND length(CAST(sql AS BLOB))<=16384 AND sql=? THEN 1 ELSE 0 END),0)
		FROM sqlite_schema WHERE name=? COLLATE NOCASE`,
		presentationWorkerDisplayNameIndex, PresentationWorkerDisplayNameIndexSQL, presentationWorkerDisplayNameIndex).Scan(&matching, &exact)
	if err != nil {
		return storageError(err)
	}
	if present && (matching != 1 || exact != 1) || !present && matching != 0 {
		return Fail("schema_invalid", "Worker display name index is unavailable.", 500)
	}
	return nil
}

type workerSchemaReader interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

type workerDataReader interface {
	workerSchemaReader
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

// ValidateWorkerSchemaV6 keeps startup and backup inspection on the same
// physical contract. Only the primary key may impose an unconditional unique
// index; the name index must not block reuse after a worker retires.
// Additional ordinary lookup indexes are harmless, but SQLite evaluates
// expressions, partial predicates, and collations when writing a worker.
func ValidateWorkerSchemaV6(ctx context.Context, q workerDataReader) error {
	var valid bool
	err := q.QueryRowContext(ctx, `SELECT
		EXISTS(SELECT 1 FROM sqlite_schema WHERE type='table' AND name='workers'
			AND length(CAST(sql AS BLOB))<=16384 AND sql=?)
		AND EXISTS(SELECT 1 FROM sqlite_schema WHERE type='index' AND name='workers_project_name'
			AND tbl_name='workers' AND length(CAST(sql AS BLOB))<=16384 AND sql=?)
		AND NOT EXISTS(SELECT 1 FROM pragma_index_list('workers') i
			WHERE (i."unique"=1 AND i.origin<>'pk')
                OR EXISTS(SELECT 1 FROM pragma_index_xinfo(i.name) WHERE key=1 AND coalesce(upper(coll),'') NOT IN ('BINARY','NOCASE','RTRIM'))
				OR ((i.name=? COLLATE NOCASE OR i.partial=1
					OR EXISTS(SELECT 1 FROM pragma_index_xinfo(i.name) WHERE key=1 AND cid=-2))
					AND NOT (i."unique"=0 AND i.partial=0 AND EXISTS(
						SELECT 1 FROM sqlite_schema WHERE type='index' AND name=i.name
							AND name=? AND tbl_name='workers' AND length(CAST(sql AS BLOB))<=16384 AND sql=?))))`,
		workersV6Table, workersV6NameIndex, presentationWorkerDisplayNameIndex,
		presentationWorkerDisplayNameIndex, PresentationWorkerDisplayNameIndexSQL).Scan(&valid)
	if err != nil {
		return storageError(err)
	}
	if !valid {
		return Fail("schema_invalid", "The worker schema layout is invalid.", 500)
	}
	valid, err = presentationV3WorkerTriggersValid(ctx, q, "workers",
		presentationV3CreateTriggerName, ProjectPresentationV3CreateTriggerSQL,
		presentationV3RenameTriggerName, ProjectPresentationV3RenameTriggerSQL)
	if err != nil {
		return storageError(err)
	}
	if !valid {
		return Fail("schema_invalid", "The worker schema layout is invalid.", 500)
	}
	return ValidateActiveWorkerNames(ctx, q)
}

// ValidateActiveWorkerNames checks the retained data independently of its
// versioned DDL, including before an older backup is opened by the v6 migration.
func ValidateActiveWorkerNames(ctx context.Context, q workerDataReader) error {
	if err := validateWorkerStorageClasses(ctx, q); err != nil {
		return err
	}
	var hasRetirements bool
	if err := q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM sqlite_schema WHERE type='table' AND name='worker_retirements')`).Scan(&hasRetirements); err != nil {
		return storageError(err)
	}
	query := `SELECT EXISTS(SELECT 1 FROM workers w`
	if hasRetirements {
		if err := ValidateWorkerRetirementsSnapshot(ctx, q); err != nil {
			return NormalizeStorageError(err)
		}
		query += ` WHERE NOT EXISTS(SELECT 1 FROM worker_retirements r WHERE r.project_id=w.project_id AND r.worker_id=w.id)`
	}
	query += ` GROUP BY w.project_id COLLATE BINARY,w.name COLLATE BINARY HAVING count(*)>1)`
	var duplicate bool
	if err := q.QueryRowContext(ctx, query).Scan(&duplicate); err != nil {
		return storageError(err)
	}
	if duplicate {
		return Fail("schema_invalid", "Active worker names are not unique within a project.", 500)
	}
	return nil
}

// Reject instead of coercing retained identifiers to text during rebuild.
func validateWorkerStorageClasses(ctx context.Context, q workerSchemaReader) error {
	var invalid bool
	if err := q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM workers
		WHERE typeof(project_id)<>'text' OR typeof(id)<>'text' OR typeof(name)<>'text')`).Scan(&invalid); err != nil {
		return storageError(err)
	}
	if invalid {
		return Fail("schema_invalid", "The retained worker identities or names are not text.", 500)
	}
	return nil
}
