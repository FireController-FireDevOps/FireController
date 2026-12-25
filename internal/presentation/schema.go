// Package presentation owns provider-free project appearance and immutable history.
package presentation

import (
	"context"
	"database/sql"

	"github.com/FireController-FireDevOps/FireController/internal/core"
)

const Domain = "project_presentation"
const SchemaVersion = 3

var presentationTables = []core.SchemaObject{
	{Type: "table", Name: "project_presentations", Table: "project_presentations", SQL: `CREATE TABLE project_presentations (
 project_id TEXT PRIMARY KEY NOT NULL,
 revision INTEGER NOT NULL CHECK(revision>=1),
 state_json TEXT NOT NULL,
 FOREIGN KEY(project_id) REFERENCES projects(id) ON DELETE CASCADE
 )`},
	{Type: "table", Name: "project_presentation_history", Table: "project_presentation_history", SQL: `CREATE TABLE project_presentation_history (
 project_id TEXT NOT NULL,
 revision INTEGER NOT NULL CHECK(revision>=1),
 actor_id TEXT NOT NULL,
 state_json TEXT NOT NULL,
 created_at TEXT NOT NULL,
 PRIMARY KEY(project_id,revision),
 FOREIGN KEY(project_id) REFERENCES project_presentations(project_id) ON DELETE CASCADE
 )`},
}

var activeWorkerDisplaySchema = []core.SchemaObject{
	{Type: "table", Name: "active_worker_display", Table: "active_worker_display", SQL: `CREATE TABLE active_worker_display (
 project_id TEXT NOT NULL,id TEXT NOT NULL,name TEXT NOT NULL,
 PRIMARY KEY(project_id,id),
 FOREIGN KEY(project_id,id) REFERENCES workers(project_id,id) ON DELETE CASCADE
)`},
	{Type: "index", Name: "active_worker_display_order", Table: "active_worker_display", SQL: `CREATE INDEX active_worker_display_order ON active_worker_display(project_id,lower(name),id)`},
	{Type: "trigger", Name: "active_worker_display_create", Table: "workers", SQL: core.ProjectPresentationV3CreateTriggerSQL},
	{Type: "trigger", Name: "active_worker_display_rename", Table: "workers", SQL: core.ProjectPresentationV3RenameTriggerSQL},
	{Type: "trigger", Name: "active_worker_display_retire", Table: "worker_retirements", SQL: core.ProjectPresentationV3RetireTriggerSQL},
	{Type: "trigger", Name: "active_worker_display_unretire", Table: "worker_retirements", SQL: core.ProjectPresentationV3UnretireTriggerSQL},
}

func EnsureSchema(ctx context.Context, store *core.Store) error {
	objects := append(append([]core.SchemaObject(nil), presentationTables...), activeWorkerDisplaySchema...)
	return store.EnsureCurrentSchemaWithInstall(ctx, Domain, SchemaVersion, objects, matchPresentationDDL,
		func(ctx context.Context, conn *sql.Conn) error {
			// A current Core store can already own workers when Presentation is
			// first installed. Materialize only this newly created projection.
			_, err := conn.ExecContext(ctx, `INSERT INTO active_worker_display(project_id,id,name)
 SELECT w.project_id,w.id,w.name FROM workers w WHERE NOT EXISTS(
  SELECT 1 FROM worker_retirements r WHERE r.project_id=w.project_id AND r.worker_id=w.id)`)
			return err
		},
		func(ctx context.Context, conn *sql.Conn) error {
			if err := core.ValidateWorkerDisplayOrderIndex(ctx, conn, true); err != nil {
				return err
			}
			if err := validateActiveWorkerDisplayObjects(ctx, conn); err != nil {
				return err
			}
			return ValidateActiveWorkerDisplayRows(ctx, conn)
		})
}

func matchPresentationDDL(actual, expected string) bool {
	return actual == expected
}

// ValidateUninstalledSchema reserves Presentation object names even when its domain is absent.
func ValidateUninstalledSchema(ctx context.Context, reader interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}) error {
	for _, object := range append(append([]core.SchemaObject(nil), presentationTables...), activeWorkerDisplaySchema...) {
		var occupied bool
		if err := reader.QueryRowContext(ctx, `SELECT EXISTS(
			SELECT 1 FROM sqlite_schema WHERE name=? COLLATE NOCASE)`, object.Name).Scan(&occupied); err != nil {
			return core.NormalizeStorageError(err)
		}
		if occupied {
			return core.Fail("schema_invalid", "An uninstalled Presentation schema has a reserved object name.", 500)
		}
	}
	return nil
}

// ValidateCurrentSchema checks the current Presentation definitions and their projection.
func ValidateCurrentSchema(ctx context.Context, reader interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}) error {
	for _, objects := range [][]core.SchemaObject{presentationTables, activeWorkerDisplaySchema} {
		if err := core.ValidateSchemaObjects(ctx, reader, Domain, objects, matchPresentationDDL); err != nil {
			return err
		}
	}
	return validateActiveWorkerDisplayObjects(ctx, reader)
}

func validateActiveWorkerDisplayObjects(ctx context.Context, reader interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}) error {
	// The canonical table declares the only implicit index; the explicit
	// ordering index is verified above. Additional attached objects can
	// impose constraints or extend writes from ordinary worker operations.
	var extras bool
	if err := reader.QueryRowContext(ctx, `SELECT EXISTS(
		SELECT 1 FROM sqlite_schema WHERE tbl_name='active_worker_display' COLLATE NOCASE
		AND type IN ('index','trigger') AND NOT (
			type='index' AND (sql IS NULL OR name='active_worker_display_order')
		))`).Scan(&extras); err != nil {
		return core.NormalizeStorageError(err)
	}
	if extras {
		return core.Fail("schema_invalid", "Active worker display projection has unexpected schema objects.", 500)
	}
	return nil
}

// ValidateActiveWorkerDisplayRows requires an exact derived copy in both
// directions, within the same snapshot as startup or backup schema inspection.
func ValidateActiveWorkerDisplayRows(ctx context.Context, reader interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}) error {
	var mismatch bool
	if err := reader.QueryRowContext(ctx, `SELECT EXISTS(
		SELECT 1 FROM workers w
		WHERE NOT EXISTS(SELECT 1 FROM worker_retirements r WHERE r.project_id=w.project_id AND r.worker_id=w.id)
		AND NOT EXISTS(SELECT 1 FROM active_worker_display a WHERE a.project_id=w.project_id AND a.id=w.id))
		OR EXISTS(
		SELECT 1 FROM active_worker_display a
		LEFT JOIN workers w ON w.project_id=a.project_id AND w.id=a.id
		WHERE w.id IS NULL OR a.name IS NOT w.name COLLATE BINARY
		OR EXISTS(SELECT 1 FROM worker_retirements r WHERE r.project_id=a.project_id AND r.worker_id=a.id))`).Scan(&mismatch); err != nil {
		return core.NormalizeStorageError(err)
	}
	if mismatch {
		return core.Fail("schema_invalid", "Active worker display projection is unavailable.", 500)
	}
	return nil
}

// ActiveWorkerDisplaySchemaSQL identifies the versioned projection used by
// active worker listings. Backup validation also uses these exact definitions.
func ActiveWorkerDisplaySchemaSQL() []string {
	statements := make([]string, 0, len(activeWorkerDisplaySchema))
	for _, object := range activeWorkerDisplaySchema {
		statements = append(statements, object.SQL)
	}
	return statements
}
