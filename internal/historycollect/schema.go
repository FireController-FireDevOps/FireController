package historycollect

import (
	"context"
	"database/sql"

	"github.com/FireController-FireDevOps/FireController/internal/core"
)

const Domain = "history_collection"
const SchemaVersion = 1

var currentSchema = []core.SchemaObject{
	{Type: "table", Name: "history_collections", Table: "history_collections", SQL: `CREATE TABLE history_collections(id TEXT NOT NULL PRIMARY KEY,project_id TEXT NOT NULL REFERENCES projects(id),repository_id INTEGER NOT NULL,actor_id TEXT NOT NULL,worker_id TEXT NOT NULL,reader_fingerprint TEXT NOT NULL,selection_json TEXT NOT NULL,state TEXT NOT NULL,revision INTEGER NOT NULL CHECK(revision>0),reason TEXT NOT NULL,position_json TEXT NOT NULL,pass_number INTEGER NOT NULL CHECK(pass_number>0),page_count INTEGER NOT NULL CHECK(page_count>=0),record_count INTEGER NOT NULL CHECK(record_count>=0),created_at TEXT NOT NULL,updated_at TEXT NOT NULL,UNIQUE(project_id,id))`},
	{Type: "table", Name: "history_collection_pages", Table: "history_collection_pages", SQL: `CREATE TABLE history_collection_pages(id TEXT NOT NULL PRIMARY KEY,project_id TEXT NOT NULL,collection_id TEXT NOT NULL,sequence INTEGER NOT NULL CHECK(sequence>0),pass_number INTEGER NOT NULL CHECK(pass_number>0),reader_fingerprint TEXT NOT NULL,pull_number INTEGER NOT NULL,resource TEXT NOT NULL,page_number INTEGER NOT NULL CHECK(page_number>0),record_count INTEGER NOT NULL CHECK(record_count>=0),body_sha256 TEXT NOT NULL,body_json TEXT NOT NULL,created_at TEXT NOT NULL,FOREIGN KEY(project_id,collection_id) REFERENCES history_collections(project_id,id),UNIQUE(project_id,collection_id,id),UNIQUE(collection_id,sequence),UNIQUE(collection_id,pass_number,page_number))`},
	{Type: "table", Name: "history_collection_seen", Table: "history_collection_seen", SQL: `CREATE TABLE history_collection_seen(project_id TEXT NOT NULL,collection_id TEXT NOT NULL,pass_number INTEGER NOT NULL CHECK(pass_number>0),record_id TEXT NOT NULL,page_id TEXT NOT NULL,PRIMARY KEY(collection_id,pass_number,record_id),FOREIGN KEY(project_id,collection_id,page_id) REFERENCES history_collection_pages(project_id,collection_id,id))`},
	{Type: "index", Name: "history_collection_pending", Table: "history_collections", SQL: `CREATE INDEX history_collection_pending ON history_collections(state,updated_at,id)`},
	{Type: "index", Name: "history_collection_project_pending", Table: "history_collections", SQL: `CREATE INDEX history_collection_project_pending ON history_collections(project_id,state)`},
}

func schemaMatches(stored, authored string) bool { return stored == authored }

// EnsureSchema creates the current catalog on a fresh store or validates it on restart.
func EnsureSchema(ctx context.Context, store *core.Store) error {
	return store.EnsureCurrentSchema(ctx, Domain, SchemaVersion, currentSchema, schemaMatches, nil)
}

func ValidateCatalog(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, installed bool) error {
	if installed {
		return core.ValidateSchemaObjects(ctx, q, Domain, currentSchema, schemaMatches)
	}
	for _, object := range currentSchema {
		var occupied bool
		if err := q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM sqlite_schema WHERE name=? COLLATE NOCASE)`, object.Name).Scan(&occupied); err != nil {
			return core.NormalizeStorageError(err)
		}
		if occupied {
			return core.Fail("schema_invalid", "The history collection domain owns an unstamped storage object.", 500)
		}
	}
	return nil
}
