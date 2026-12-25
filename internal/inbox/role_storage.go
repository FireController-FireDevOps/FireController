package inbox

import (
	"context"
	"database/sql"
	"strconv"

	"github.com/FireController-FireDevOps/FireController/internal/core"
)

const RolesDomain = "project_roles"

const rolesSchemaVersion = 1

var currentRolesSchema = []core.SchemaObject{
	{Type: "table", Name: "project_roles", Table: "project_roles", SQL: `CREATE TABLE project_roles (project_id TEXT NOT NULL REFERENCES projects(id),role TEXT NOT NULL CHECK(length(role) BETWEEN 1 AND 63),worker_id TEXT,revision INTEGER NOT NULL CHECK(revision>=1),actor_id TEXT NOT NULL,updated_at TEXT NOT NULL,PRIMARY KEY(project_id,role),FOREIGN KEY(project_id,worker_id) REFERENCES workers(project_id,id))`},
	{Type: "table", Name: "project_role_history", Table: "project_role_history", SQL: `CREATE TABLE project_role_history (sequence INTEGER PRIMARY KEY AUTOINCREMENT,project_id TEXT NOT NULL REFERENCES projects(id),role TEXT NOT NULL,revision INTEGER NOT NULL CHECK(revision>=1),worker_id TEXT,actor_id TEXT NOT NULL,actor_worker_id TEXT NOT NULL,created_at TEXT NOT NULL,UNIQUE(project_id,role,revision),FOREIGN KEY(project_id,worker_id) REFERENCES workers(project_id,id))`},
}

func EnsureRolesSchema(ctx context.Context, store *core.Store) error {
	return store.EnsureCurrentSchema(ctx, RolesDomain, rolesSchemaVersion, currentRolesSchema, matchRolesDDL, func(ctx context.Context, conn *sql.Conn) error {
		return validateRolesStamp(ctx, conn)
	})
}

func ValidateRolesSchema(ctx context.Context, q queryer) error {
	if err := validateRolesStamp(ctx, q); err != nil {
		return err
	}
	return core.ValidateSchemaObjects(ctx, q, RolesDomain, currentRolesSchema, matchRolesDDL)
}

// Match the notice reader's exact Roles definitions, not Inbox's normalized DDL.
func matchRolesDDL(actual, expected string) bool {
	return actual == expected
}

// Match the exact canonical stamp required by the Reviews notice recipient reader.
func validateRolesStamp(ctx context.Context, q queryer) error {
	var canonical bool
	err := q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM main.metadata WHERE key=? AND typeof(value)='text' AND value=? COLLATE BINARY)`,
		"schema:"+RolesDomain, strconv.Itoa(rolesSchemaVersion)).Scan(&canonical)
	if err != nil {
		return err
	}
	if !canonical {
		return core.Fail("schema_invalid", "The project_roles schema does not have its canonical TEXT stamp.", 500)
	}
	return nil
}

// ValidateAbsentRolesSchema checks the same reserved names as first startup,
// across all SQLite object kinds. It does not install or alter the domain.
func ValidateAbsentRolesSchema(ctx context.Context, q queryer) error {
	for _, object := range currentRolesSchema {
		var occupied bool
		if err := q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM sqlite_schema WHERE name=? COLLATE NOCASE)`, object.Name).Scan(&occupied); err != nil {
			return err
		}
		if occupied {
			return core.Fail("schema_invalid", "An unstamped project_roles schema already has storage objects.", 500)
		}
	}
	return nil
}
