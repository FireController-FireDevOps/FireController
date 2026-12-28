// Package coordimport validates and retains prepared native coordination history.
package coordimport

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/FireController-FireDevOps/FireController/internal/coordimportmodel"
	"github.com/FireController-FireDevOps/FireController/internal/core"
)

type Batch = coordimportmodel.Batch
type ApplyRequest = coordimportmodel.ApplyRequest
type Counts = coordimportmodel.Counts
type Preview = coordimportmodel.Preview
type Mapping = coordimportmodel.Mapping
type Receipt = coordimportmodel.Receipt
type MessageMapping = coordimportmodel.MessageMapping

const Domain = "coordination_import"
const SchemaVersion = 2

var currentSchema = []core.SchemaObject{
	{Type: "table", Name: "coordination_import_state", Table: "coordination_import_state", SQL: `CREATE TABLE coordination_import_state(project_id TEXT PRIMARY KEY REFERENCES projects(id),revision INTEGER NOT NULL CHECK(revision>=1))`},
	{Type: "table", Name: "coordination_import_records", Table: "coordination_import_records", SQL: `CREATE TABLE coordination_import_records(project_id TEXT NOT NULL,source TEXT NOT NULL,source_key TEXT NOT NULL,job_id TEXT NOT NULL,import_revision INTEGER NOT NULL,item_sha256 TEXT NOT NULL,source_sha256 TEXT NOT NULL,item_json TEXT NOT NULL,created_at TEXT NOT NULL,PRIMARY KEY(project_id,source,source_key),UNIQUE(project_id,job_id),FOREIGN KEY(project_id,job_id) REFERENCES jobs(project_id,id),FOREIGN KEY(project_id,import_revision) REFERENCES coordination_import_batches(project_id,revision) DEFERRABLE INITIALLY DEFERRED)`},
	{Type: "table", Name: "coordination_import_batches", Table: "coordination_import_batches", SQL: `CREATE TABLE coordination_import_batches(project_id TEXT NOT NULL,revision INTEGER NOT NULL CHECK(revision>=1),source TEXT NOT NULL,source_sha256 TEXT NOT NULL,payload_sha256 TEXT NOT NULL,actor_id TEXT NOT NULL,worker_id TEXT NOT NULL,created_at TEXT NOT NULL,PRIMARY KEY(project_id,revision),FOREIGN KEY(project_id) REFERENCES projects(id))`},
	{Type: "table", Name: "coordination_import_messages", Table: "coordination_import_messages", SQL: messageSchemaSQL},
}

func EnsureSchema(ctx context.Context, store *core.Store) error {
	return store.EnsureCurrentSchema(ctx, Domain, SchemaVersion, currentSchema, matchSchemaDDL, func(ctx context.Context, conn *sql.Conn) error {
		// A first installation writes the canonical TEXT stamp before this
		// callback; a retained BLOB must not pass through string scanning.
		if err := validateCurrentStamp(ctx, conn); err != nil {
			return err
		}
		return validateOwnedIndexes(ctx, conn)
	})
}

func matchSchemaDDL(actual, expected string) bool {
	return actual == expected
}

func conflict() error {
	return core.Fail("coordination_import_conflict", "The destination revision or a retained source mapping conflicts; inspect the destination and preview again.", 409)
}
func digest(data []byte) string { sum := sha256.Sum256(data); return hex.EncodeToString(sum[:]) }

// SQLite stores TEXT as UTF-8 or UTF-16. Bound bytes before scanning,
// then keep the canonical UTF-8 checks on the projected values.
const importStorageTextScale = `(SELECT CASE encoding WHEN 'UTF-8' THEN 1 WHEN 'UTF-16le' THEN 2 WHEN 'UTF-16be' THEN 2 END FROM pragma_encoding)`

func validHash(s string) bool { return len(s) == 64 && strings.Trim(s, "0123456789abcdef") == "" }

func validSource(source string) bool {
	return source != "" && len(source) <= 200 && utf8.ValidString(source) &&
		strings.TrimSpace(source) == source && strings.IndexFunc(source, unicode.IsControl) < 0
}

func resourceID(project, source, kind, parent, key string) string {
	body, _ := json.Marshal([]string{project, source, kind, parent, key})
	return kind + "_" + digest(body)[:32]
}
