package inbox

import (
	"context"

	"github.com/FireController-FireDevOps/FireController/internal/core"
)

const AttentionDomain = "inbox_attention"
const AttentionSchemaVersion = 4

var attentionSchema = []core.SchemaObject{
	{Type: "table", Name: "inbox_attention", Table: "inbox_attention", SQL: `CREATE TABLE inbox_attention (
 project_id TEXT NOT NULL,
 message_id TEXT NOT NULL,
 pull_number INTEGER NOT NULL CHECK(pull_number BETWEEN 0 AND 2147483647),
 lane TEXT NOT NULL CHECK(lane IN ('','cli','hosted')),
 kind TEXT NOT NULL CHECK(kind IN ('pull_terminal','automatic_stop','stop','capture','evidence','health','rounds')),
 operation_id TEXT NOT NULL,
 evidence_id TEXT NOT NULL,
 inactive INTEGER NOT NULL CHECK(inactive IN (0,1)),
 PRIMARY KEY(project_id,message_id),
 FOREIGN KEY(project_id,message_id) REFERENCES inbox_messages(project_id,id),
 CHECK((kind='health' AND pull_number=0 AND lane='' AND operation_id<>'' AND evidence_id='') OR
   (kind='pull_terminal' AND pull_number>0 AND lane='' AND operation_id='' AND evidence_id='') OR
   (kind='rounds' AND pull_number>0 AND lane<>'' AND operation_id='' AND evidence_id='') OR
   (kind NOT IN ('pull_terminal','health','rounds') AND pull_number>0 AND lane<>'' AND operation_id<>'' AND ((kind='evidence')=(evidence_id<>''))))
)`},
	{Type: "index", Name: "inbox_attention_observed_snapshot", Table: "events", SQL: AttentionObservationIndexSQL},
	{Type: "index", Name: "inbox_attention_subject", Table: "inbox_attention", SQL: `CREATE INDEX inbox_attention_subject ON inbox_attention(project_id,pull_number,kind,lane) WHERE inactive=0`},
	{Type: "index", Name: "inbox_attention_pull_evidence", Table: "inbox_attention", SQL: `CREATE INDEX inbox_attention_pull_evidence ON inbox_attention(project_id,pull_number,evidence_id) WHERE kind='evidence'`},
	{Type: "index", Name: "inbox_attention_operation", Table: "inbox_attention", SQL: `CREATE INDEX inbox_attention_operation ON inbox_attention(project_id,operation_id) WHERE operation_id<>''`},
	{Type: "index", Name: "inbox_attention_evidence", Table: "inbox_attention", SQL: `CREATE INDEX inbox_attention_evidence ON inbox_attention(project_id,evidence_id) WHERE kind='evidence'`},
}

func EnsureAttentionSchema(ctx context.Context, store *core.Store) error {
	return store.EnsureCurrentSchema(ctx, AttentionDomain, AttentionSchemaVersion, attentionSchema, matchInboxDDL, nil)
}

func ValidateAttentionCatalog(ctx context.Context, q queryer, version int) error {
	switch version {
	case 0:
		for _, object := range attentionSchema {
			var exists bool
			if err := q.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM sqlite_schema WHERE name=? COLLATE NOCASE)", object.Name).Scan(&exists); err != nil {
				return core.NormalizeStorageError(err)
			}
			if exists {
				return core.Fail("schema_invalid", "Unstamped Inbox Attention storage is present.", 500)
			}
		}
		return nil
	case AttentionSchemaVersion:
		return core.ValidateSchemaObjects(ctx, q, AttentionDomain, attentionSchema, matchInboxDDL)
	default:
		return core.Fail("schema_invalid", "The Inbox Attention schema is not supported.", 500)
	}
}
