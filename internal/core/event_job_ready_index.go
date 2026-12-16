package core

import (
	"context"
)

const eventJobReadyIndexDomain = "event_job_ready_index"

// EventJobReadyIndexSchemaVersion is the current job-ready index domain.
const EventJobReadyIndexSchemaVersion = 1

// EventJobReadyIndexName is the reserved physical job-ready index.
const EventJobReadyIndexName = "events_job_ready_resource_sequence"

const eventJobReadyIndexSchemaSQL = `CREATE INDEX ` + EventJobReadyIndexName + ` ON events(project_id,resource_id,sequence) WHERE event_type='job.ready'`

func (s *Store) ensureEventJobReadyIndex(ctx context.Context) error {
	return s.EnsureCurrentSchema(ctx, eventJobReadyIndexDomain, EventJobReadyIndexSchemaVersion, []SchemaObject{
		{Type: "index", Name: EventJobReadyIndexName, Table: "events", SQL: eventJobReadyIndexSchemaSQL},
	}, exactSchemaDDL, nil)
}

// ValidateEventJobReadyIndex checks the exact stamped owner and definition.
// Before installation the reserved SQLite name must be unused.
func ValidateEventJobReadyIndex(ctx context.Context, q workerSchemaReader, required bool) error {
	var names, exact int
	err := q.QueryRowContext(ctx, `SELECT count(*),coalesce(sum(CASE
		WHEN type='index' AND name=? AND tbl_name='events'
		AND octet_length(sql)<=16384 AND sql=? THEN 1 ELSE 0 END),0)
		FROM sqlite_schema WHERE name=? COLLATE NOCASE`,
		EventJobReadyIndexName, eventJobReadyIndexSchemaSQL, EventJobReadyIndexName).Scan(&names, &exact)
	if err != nil {
		return storageError(err)
	}
	if (required && (names != 1 || exact != 1)) || (!required && names != 0) {
		return Fail("schema_invalid", "The job-ready event index layout is invalid.", 500)
	}
	return nil
}
