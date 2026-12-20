package core

import (
	"context"
	"database/sql"
)

// NamedCIWatchDomain is an additive catalog on base schema v8. It owns only
// retained watch rows and their pending lookup, not inbox or base tables.
const NamedCIWatchDomain = "named_ci_watch"
const NamedCIWatchSchemaVersion = 1

const namedCIWatchSchema = `CREATE TABLE named_ci_watches(
 id TEXT PRIMARY KEY,
 instance_id TEXT NOT NULL,
 project_id TEXT NOT NULL,
 worker_id TEXT NOT NULL,
 credential_id TEXT NOT NULL REFERENCES credentials(id) ON DELETE CASCADE,
 identity_json TEXT NOT NULL CHECK(length(CAST(identity_json AS BLOB)) BETWEEN 2 AND 4096),
 expires_at TEXT NOT NULL,
 settled_at TEXT,
 FOREIGN KEY(project_id,worker_id) REFERENCES workers(project_id,id) ON DELETE CASCADE
)`

const namedCIWatchPendingIndex = `CREATE INDEX named_ci_watch_pending ON named_ci_watches(instance_id,expires_at,id) WHERE settled_at IS NULL`

// NamedCIWatchSchemaSQL exposes canonical definitions for backup admission.
func NamedCIWatchSchemaSQL() []string {
	return []string{namedCIWatchSchema, namedCIWatchPendingIndex}
}

// EnsureNamedCIWatchSchema validates or installs the versioned additive domain
// without changing authority, touching existing domain rows, or starting a watcher.
func EnsureNamedCIWatchSchema(ctx context.Context, s *Store) error {
	objects := []SchemaObject{
		{Type: "table", Name: "named_ci_watches", Table: "named_ci_watches", SQL: namedCIWatchSchema},
		{Type: "index", Name: "named_ci_watch_pending", Table: "named_ci_watches", SQL: namedCIWatchPendingIndex},
	}
	return s.EnsureCurrentSchema(ctx, NamedCIWatchDomain, NamedCIWatchSchemaVersion, objects, exactSchemaDDL, func(ctx context.Context, q *sql.Conn) error {
		// Authored DDL and its implicit PK index are validated by SQLite. Do
		// not accept extra indexes or triggers that can alter domain writes.
		var extra bool
		err := q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM sqlite_schema
 WHERE tbl_name='named_ci_watches' COLLATE NOCASE AND (type='trigger' OR
 (type='index' AND NOT (name='named_ci_watch_pending' OR
 (name='sqlite_autoindex_named_ci_watches_1' AND sql IS NULL)))))`).Scan(&extra)
		if err != nil {
			return err
		}
		if extra {
			return Fail("schema_invalid", "The named CI watch schema has extra storage objects.", 500)
		}
		return nil
	})
}
