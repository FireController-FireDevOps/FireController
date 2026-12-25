package jobs

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"strings"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/jobblocker"
	"github.com/FireController-FireDevOps/FireController/internal/strictjson"
)

// The Jobs-owned side table is linked to the exact retained audit event.
// No job history or public event projection includes its reason.
const typedWaitAuditV1Schema = `CREATE TABLE job_typed_wait_audit_v1 (
	event_sequence INTEGER PRIMARY KEY REFERENCES events(sequence) ON DELETE CASCADE,
	reason BLOB NOT NULL CHECK(typeof(reason)='blob' AND length(reason) BETWEEN 1 AND 4096)
)`

const TypedWaitAuditDomain = "job_typed_wait_audit"
const TypedWaitAuditSchemaVersion = 1
const TypedWaitAuditTable = "job_typed_wait_audit_v1"

var typedWaitAuditObjects = []core.SchemaObject{
	{Type: "table", Name: TypedWaitAuditTable, Table: TypedWaitAuditTable, SQL: typedWaitAuditV1Schema},
}

// EnsureTypedWaitAuditSchema provisions the additive domain during exclusive
// Jobs startup. Inactive backup inventory never invokes this installer.
func EnsureTypedWaitAuditSchema(ctx context.Context, store *core.Store) error {
	return store.EnsureCurrentSchema(ctx, TypedWaitAuditDomain, TypedWaitAuditSchemaVersion, typedWaitAuditObjects, matchJobsDDL,
		func(ctx context.Context, conn *sql.Conn) error { return validateTypedWaitAuditV1(ctx, conn) })
}

func TypedWaitAuditSchemaSQL() []string { return []string{typedWaitAuditV1Schema} }

// ValidateTypedWaitAuditSnapshot is for inactive backup inventory only. It
// never surfaces reason bytes and never upgrades a predecessor snapshot.
func ValidateTypedWaitAuditSnapshot(ctx context.Context, q interface {
	typedWaitAuditQuery
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, installed bool) error {
	if installed {
		return validateTypedWaitAuditV1(ctx, q)
	}
	var marker bool
	err := q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM events
 WHERE event_type='job.blocker_cleared' AND
 CASE WHEN typeof(payload_json)='text' AND octet_length(payload_json)<=?*octet_length('a')
           AND json_valid(payload_json) THEN json_type(payload_json,'$.reason_storage') IS NOT NULL ELSE 0 END
)`, core.MaxEventPayloadBytes).Scan(&marker)
	if err != nil {
		return err
	}
	if marker {
		return errTypedWaitAuditV1
	}
	return nil
}

const waitAuditKind = "job.blocker_cleared"

type waitAuditReference struct {
	BlockerID     string `json:"blocker_id"`
	ReasonSHA256  string `json:"reason_sha256"`
	ReasonStorage string `json:"reason_storage"`
}

func typedWaitAuditDigest(reason []byte) string {
	digest := sha256.Sum256(reason)
	return hex.EncodeToString(digest[:])
}

func inlineTypedWaitAudit(clear typedWaitClear) map[string]string {
	return map[string]string{"blocker_id": clear.ID, "reason": clear.Reason}
}

// appendTypedWaitAuditV1 must run only inside the existing authorized,
// revision-checked clear transaction after the exact scoped delete succeeded.
// Any caller must roll back that transaction on error. A retained side record
// is never populated from caller-supplied event or sequence identity.
func appendTypedWaitAuditV1(ctx context.Context, tx *sql.Tx, scope core.Scope, next job, clear typedWaitClear) error {
	if next.ID == "" || next.ProjectID != scope.ProjectID || next.Revision < 1 ||
		!jobblocker.Clear(clear).Valid() || strings.TrimSpace(clear.Reason) == "" {
		return errTypedWaitAuditV1
	}
	fields := inlineTypedWaitAudit(clear)
	raw, err := json.Marshal(fields)
	if err != nil {
		return err
	}
	if len(raw) <= core.MaxEventPayloadBytes {
		return core.AppendEvent(ctx, tx, scope, waitAuditKind, next.ID, next.Revision, fields)
	}
	event, err := core.AppendEventSequence(ctx, tx, scope, waitAuditKind, next.ID, next.Revision,
		waitAuditReference{BlockerID: clear.ID, ReasonStorage: "v1", ReasonSHA256: typedWaitAuditDigest([]byte(clear.Reason))})
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO job_typed_wait_audit_v1(event_sequence,reason) VALUES(?,?)`, event, []byte(clear.Reason))
	return err
}

var errTypedWaitAuditV1 = core.Fail("schema_invalid", "Typed wait audit storage is invalid.", 500)

type typedWaitAuditQuery interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

// validateTypedWaitAuditV1 streams the union of both sides of the
// relationship, so a marker without detail and an orphan detail both fail.
// No reason or private event is projected outside the store.
func validateTypedWaitAuditV1(ctx context.Context, q typedWaitAuditQuery) error {
	rows, err := q.QueryContext(ctx, `WITH keys(sequence) AS (
	SELECT event_sequence FROM job_typed_wait_audit_v1
	UNION
	SELECT sequence FROM events WHERE event_type='job.blocker_cleared'
	  AND CASE WHEN typeof(payload_json)='text' AND octet_length(payload_json)<=?*octet_length('a')
	           AND json_valid(payload_json) THEN json_type(payload_json,'$.reason_storage') IS NOT NULL ELSE 0 END
)
SELECT e.event_type,e.project_id,e.resource_id,e.revision,e.actor_id,
	CASE WHEN typeof(e.payload_json)='text' AND octet_length(e.payload_json)<=?*octet_length('a') THEN e.payload_json END,
	CASE WHEN typeof(d.reason)='blob' AND length(d.reason) BETWEEN 1 AND ? THEN d.reason END
FROM keys k LEFT JOIN events e ON e.sequence=k.sequence
LEFT JOIN job_typed_wait_audit_v1 d ON d.event_sequence=k.sequence
ORDER BY k.sequence`, core.MaxEventPayloadBytes, core.MaxEventPayloadBytes, jobblocker.MaxTextBytes)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var kind, project, job, actor, payload sql.NullString
		var revision sql.NullInt64
		var reason []byte
		if err := rows.Scan(&kind, &project, &job, &revision, &actor, &payload, &reason); err != nil {
			return err
		}
		var marker waitAuditReference
		if kind.String != waitAuditKind || project.String == "" || job.String == "" ||
			actor.String == "" || revision.Int64 < 1 || !payload.Valid ||
			len(payload.String) > core.MaxEventPayloadBytes ||
			strictjson.Decode([]byte(payload.String), &marker) != nil || marker.ReasonStorage != "v1" ||
			marker.ReasonSHA256 != typedWaitAuditDigest(reason) {
			return errTypedWaitAuditV1
		}
		clear := typedWaitClear{ID: marker.BlockerID, Reason: string(reason)}
		if !jobblocker.Clear(clear).Valid() || strings.TrimSpace(clear.Reason) == "" {
			return errTypedWaitAuditV1
		}
		original, err := json.Marshal(inlineTypedWaitAudit(clear))
		if err != nil || len(original) <= core.MaxEventPayloadBytes {
			return errTypedWaitAuditV1
		}
	}
	return rows.Err()
}
