package inbox

import (
	"context"

	"github.com/benhook1013/FireController/internal/core"
)

const RolesDomain = "project_roles"

var currentRolesSchema = []core.SchemaObject{
	{Type: "table", Name: "project_roles", Table: "project_roles", SQL: `CREATE TABLE project_roles (project_id TEXT NOT NULL REFERENCES projects(id),role TEXT NOT NULL CHECK(length(role) BETWEEN 1 AND 63),worker_id TEXT,revision INTEGER NOT NULL CHECK(revision>=1),actor_id TEXT NOT NULL,updated_at TEXT NOT NULL,PRIMARY KEY(project_id,role),FOREIGN KEY(project_id,worker_id) REFERENCES workers(project_id,id))`},
	{Type: "table", Name: "project_role_history", Table: "project_role_history", SQL: `CREATE TABLE project_role_history (sequence INTEGER PRIMARY KEY AUTOINCREMENT,project_id TEXT NOT NULL REFERENCES projects(id),role TEXT NOT NULL,revision INTEGER NOT NULL CHECK(revision>=1),worker_id TEXT,actor_id TEXT NOT NULL,actor_worker_id TEXT NOT NULL,created_at TEXT NOT NULL,UNIQUE(project_id,role,revision),FOREIGN KEY(project_id,worker_id) REFERENCES workers(project_id,id))`},
}

func EnsureRolesSchema(ctx context.Context, store *core.Store) error {
	return store.EnsureCurrentSchema(ctx, RolesDomain, 1, currentRolesSchema, matchInboxDDL, nil)
}

func ValidateRolesSchema(ctx context.Context, q queryer) error {
	return core.ValidateSchemaObjects(ctx, q, RolesDomain, currentRolesSchema, matchInboxDDL)
}
