package inbox

import (

	"github.com/FireController-FireDevOps/FireController/internal/core"
)

const AttentionDomain = "inbox_attention"
const AttentionSchemaVersion = 4
	{Type: "index", Name: "inbox_attention_observed_snapshot", Table: "events", SQL: AttentionObservationIndexSQL},
	{Type: "index", Name: "inbox_attention_subject", Table: "inbox_attention", SQL: `CREATE INDEX inbox_attention_subject ON inbox_attention(project_id,pull_number,kind,lane) WHERE inactive=0`},
	{Type: "index", Name: "inbox_attention_pull_evidence", Table: "inbox_attention", SQL: `CREATE INDEX inbox_attention_pull_evidence ON inbox_attention(project_id,pull_number,evidence_id) WHERE kind='evidence'`},
	{Type: "index", Name: "inbox_attention_operation", Table: "inbox_attention", SQL: `CREATE INDEX inbox_attention_operation ON inbox_attention(project_id,operation_id) WHERE operation_id<>''`},
	{Type: "index", Name: "inbox_attention_evidence", Table: "inbox_attention", SQL: `CREATE INDEX inbox_attention_evidence ON inbox_attention(project_id,evidence_id) WHERE kind='evidence'`},
}
