package projectmap

import (
	"context"
	"database/sql"

	"github.com/FireController-FireDevOps/FireController/internal/core"
)

const CurrentSchemaVersion = 12

// ValidateCurrentSchema checks the current layout for startup and backup reads.
func ValidateCurrentSchema(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}) error {
	return core.ValidateSchemaObjects(ctx, q, "project_map", projectmapCurrentSchema, SchemaDefinitionsMatch)
}

// ValidateArchivedCurrentSchema admits the v12 archive layout that predated
// seven historically optional derived lookup indexes. It is not a startup or activation validator.
func ValidateArchivedCurrentSchema(ctx context.Context, q mapSchemaReader) error {
	objects := make([]core.SchemaObject, 0, len(projectmapCurrentSchema))
	for _, object := range projectmapCurrentSchema {
		switch object.Name {
		case "project_map_first_capture_source_revision",
			"project_map_import_item_source_revision",
			"project_map_import_membership_source_revision",
			"project_map_approval_entry_revision",
			"project_map_approval_source_revision",
			"project_map_latest_approval_source_revision",
			"project_map_initial_capture_source_revision":
			var present bool
			err := q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM sqlite_schema WHERE name=? COLLATE NOCASE)`, object.Name).Scan(&present)
			if err != nil {
				return core.NormalizeStorageError(err)
			}
			if !present {
				continue
			}
		}
		objects = append(objects, object)
	}
	return core.ValidateSchemaObjects(ctx, q, "project_map", objects, SchemaDefinitionsMatch)
}

var projectmapCurrentSchema = []core.SchemaObject{
	{Type: "table", Name: "job_workstream_history", Table: "job_workstream_history", SQL: `CREATE TABLE job_workstream_history (
 project_id TEXT NOT NULL,
 job_id TEXT NOT NULL,
 revision INTEGER NOT NULL CHECK(revision>=1),
 workstream_id TEXT,
 workstream_title TEXT NOT NULL,
 actor_id TEXT NOT NULL,
 job_revision INTEGER NOT NULL CHECK(job_revision>=1),
 created_at TEXT NOT NULL,
 PRIMARY KEY(project_id,job_id,revision),
 FOREIGN KEY(project_id,job_id) REFERENCES jobs(project_id,id) ON DELETE CASCADE,
 FOREIGN KEY(project_id,workstream_id) REFERENCES project_map_entries(project_id,id)
 )`},
	{Type: "table", Name: "job_workstreams", Table: "job_workstreams", SQL: `CREATE TABLE job_workstreams (
 project_id TEXT NOT NULL,
 job_id TEXT NOT NULL,
 revision INTEGER NOT NULL CHECK(revision>=1),
 workstream_id TEXT,
 workstream_title TEXT NOT NULL,
 PRIMARY KEY(project_id,job_id),
 FOREIGN KEY(project_id,job_id) REFERENCES jobs(project_id,id) ON DELETE CASCADE,
 FOREIGN KEY(project_id,workstream_id) REFERENCES project_map_entries(project_id,id)
 )`},
	{Type: "table", Name: "project_map_entries", Table: "project_map_entries", SQL: mapEntriesSectionDDL()},
	{Type: "table", Name: "project_map_entry_history", Table: "project_map_entry_history", SQL: mapEntryHistoryDDL},
	{Type: "table", Name: "project_map_import_approval_history", Table: "project_map_import_approval_history", SQL: ImportApprovalHistorySchemaSQL()},
	{Type: "table", Name: "project_map_import_approvals", Table: "project_map_import_approvals", SQL: ImportApprovalSchemaSQL()},
	{Type: "table", Name: "project_map_import_first_captures", Table: "project_map_import_first_captures", SQL: ImportFirstCaptureSchemaSQL()},
	{Type: "table", Name: "project_map_import_history", Table: "project_map_import_history", SQL: ImportHistoryTableSchemaSQL()},
	{Type: "table", Name: "project_map_import_identities", Table: "project_map_import_identities", SQL: ImportIdentitySchemaSQL()},
	{Type: "table", Name: "project_map_import_initial_captures", Table: "project_map_import_initial_captures", SQL: ImportInitialCaptureSchemaSQL()},
	{Type: "table", Name: "project_map_import_items", Table: "project_map_import_items", SQL: ImportItemTableSchemaSQL()},
	{Type: "table", Name: "project_map_import_latest_occurrences", Table: "project_map_import_latest_occurrences", SQL: ImportLatestOccurrenceSchemaSQL()},
	{Type: "table", Name: "project_map_import_membership", Table: "project_map_import_membership", SQL: ImportMembershipSchemaSQL()},
	{Type: "table", Name: "project_map_import_source_proofs", Table: "project_map_import_source_proofs", SQL: ImportSourceProofSchemaSQL()},
	{Type: "table", Name: "project_map_import_sources", Table: "project_map_import_sources", SQL: ImportSourceTableSchemaSQL()},
	{Type: "index", Name: "project_map_approval_entry_revision", Table: "project_map_import_approval_history", SQL: importApprovalEntryRevisionIndexDDL},
	{Type: "index", Name: "project_map_approval_source_revision", Table: "project_map_import_approval_history", SQL: importApprovalRevisionIndexDDL},
	{Type: "index", Name: "project_map_entries_editorial_order", Table: "project_map_entries", SQL: editorialIndexDDL},
	{Type: "index", Name: "project_map_entries_kind_order", Table: "project_map_entries", SQL: `CREATE INDEX project_map_entries_kind_order ON project_map_entries(project_id,archived,kind,id)`},
	{Type: "index", Name: "project_map_entries_order", Table: "project_map_entries", SQL: `CREATE INDEX project_map_entries_order ON project_map_entries(project_id,archived,id)`},
	{Type: "index", Name: "project_map_first_capture_source_revision", Table: "project_map_import_first_captures", SQL: ImportFirstCaptureSourceRevisionIndexSchemaSQL()},
	{Type: "index", Name: "project_map_import_item_source_revision", Table: "project_map_import_items", SQL: importItemSourceRevisionIndexDDL},
	{Type: "index", Name: "project_map_import_latest_occurrence_source_revision", Table: "project_map_import_latest_occurrences", SQL: ImportLatestOccurrenceSourceRevisionIndexSchemaSQL()},
	{Type: "index", Name: "project_map_import_membership_source_revision", Table: "project_map_import_membership", SQL: ImportMembershipSourceRevisionIndexSchemaSQL()},
	{Type: "index", Name: "project_map_initial_capture_source_revision", Table: "project_map_import_initial_captures", SQL: ImportInitialCaptureSourceRevisionIndexSchemaSQL()},
	{Type: "index", Name: "project_map_latest_approval_source_revision", Table: "project_map_import_approvals", SQL: importLatestApprovalSourceRevisionIndexDDL},
}
