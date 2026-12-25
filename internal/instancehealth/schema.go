// Package instancehealth owns the schema for persistent instance health records.
package instancehealth

import (
	"context"
	"database/sql"
	"strings"

	"github.com/FireController-FireDevOps/FireController/internal/core"
)

const Domain = "instance_health"
const SchemaVersion = 7
const reportPredecessor = 6

// These definitions match the schema in the live-version baseline.
var predecessorSchema = []core.SchemaObject{
	{Type: "table", Name: "instance_health_settings", Table: "instance_health_settings", SQL: `CREATE TABLE instance_health_settings (id INTEGER PRIMARY KEY CHECK(id=1),operations_home_project_id TEXT NOT NULL REFERENCES projects(id),actor_id TEXT NOT NULL,updated_at TEXT NOT NULL)`},
	{Type: "table", Name: "instance_operators", Table: "instance_operators", SQL: `CREATE TABLE instance_operators (project_id TEXT NOT NULL,worker_id TEXT NOT NULL,PRIMARY KEY(project_id,worker_id),FOREIGN KEY(project_id,worker_id) REFERENCES workers(project_id,id))`},
	{Type: "table", Name: "instance_boots", Table: "instance_boots", SQL: `CREATE TABLE instance_boots (id TEXT PRIMARY KEY,instance_id TEXT NOT NULL,started_at TEXT NOT NULL,clean_shutdown INTEGER NOT NULL CHECK(clean_shutdown IN (0,1)),stopped_at TEXT NOT NULL)`},
	{Type: "table", Name: "instance_health_issues", Table: "instance_health_issues", SQL: `CREATE TABLE instance_health_issues (id TEXT PRIMARY KEY,kind TEXT NOT NULL CHECK(kind IN ('backup_local','backup_offsite','unclean_restart','stuck_review_operation','disk_low','memory_high','restore_proof','wake_failed','wake_stuck','controller_fault','review_blocked','branch_ci_failed','job_blocked','job_quiet','worker_startup_missing','deploy_wait')),subject TEXT NOT NULL CHECK(length(CAST(subject AS BLOB))<=160),severity TEXT NOT NULL CHECK(severity IN ('warning','critical')),state TEXT NOT NULL CHECK(state IN ('open','resolved')),first_seen_at TEXT NOT NULL,last_seen_at TEXT NOT NULL,occurrences INTEGER NOT NULL CHECK(occurrences>=1),detail TEXT NOT NULL CHECK(length(CAST(detail AS BLOB))<=400),resolved_at TEXT NOT NULL,resolution_note TEXT NOT NULL CHECK(length(CAST(resolution_note AS BLOB))<=400),notified_at TEXT NOT NULL,reminders INTEGER NOT NULL CHECK(reminders BETWEEN 0 AND 3),last_reminder_at TEXT NOT NULL,last_push_at TEXT NOT NULL,clear_pushed_at TEXT NOT NULL,project_id TEXT NOT NULL DEFAULT '',recipient TEXT NOT NULL DEFAULT '',escalated_at TEXT NOT NULL DEFAULT '',excluded_worker TEXT NOT NULL DEFAULT '',CHECK((state='open')=(resolved_at='')),CHECK((project_id='')=(recipient='')))`},
	{Type: "index", Name: "instance_boots_started", Table: "instance_boots", SQL: `CREATE INDEX instance_boots_started ON instance_boots(started_at)`},
	{Type: "index", Name: "instance_health_issues_open", Table: "instance_health_issues", SQL: `CREATE UNIQUE INDEX instance_health_issues_open ON instance_health_issues(kind,subject) WHERE state='open'`},
	{Type: "index", Name: "instance_health_issues_recent", Table: "instance_health_issues", SQL: `CREATE INDEX instance_health_issues_recent ON instance_health_issues(state,last_seen_at)`},
	{Type: "index", Name: "job_creator_event", Table: "events", SQL: `CREATE INDEX job_creator_event ON events(project_id,resource_id) WHERE event_type='job.created' AND revision=1`},
}

const reportIdentityColumn = "report_identity TEXT NOT NULL DEFAULT '' CHECK(report_identity='' OR (length(report_identity)=132 AND substr(report_identity,1,3)='h1:'))"
const reportOpenIndex = "CREATE UNIQUE INDEX instance_health_issues_open ON instance_health_issues(kind,CASE WHEN report_identity='' THEN subject ELSE report_identity END) WHERE state='open'"
const reportQuotaIndex = "CREATE INDEX instance_health_report_quota ON instance_health_issues(kind,report_identity,state,first_seen_at) WHERE report_identity<>''"

var schema = func() []core.SchemaObject {
	objects := append([]core.SchemaObject(nil), predecessorSchema...)
	for i := range objects {
		switch objects[i].Name {
		case "instance_health_issues":
			old := objects[i].SQL
			at := strings.Index(old, ",CHECK((state=")
			objects[i].SQL = old[:at] + ", " + reportIdentityColumn + old[at:]
		case "instance_health_issues_open":
			objects[i].SQL = reportOpenIndex
		}
	}
	return append(objects, core.SchemaObject{Type: "index", Name: "instance_health_report_quota", Table: "instance_health_issues", SQL: reportQuotaIndex})
}()

type catalogReader interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func EnsureSchema(ctx context.Context, store *core.Store) error {
	return store.EnsureCurrentSchema(ctx, Domain, SchemaVersion, schema, exactDefinition, func(ctx context.Context, conn *sql.Conn) error {
		return validateOwnedObjects(ctx, conn, len(schema)-1)
	})
}

func ValidateCatalog(ctx context.Context, q catalogReader, installed bool) error {
	if !installed {
		for _, object := range schema {
			var occupied bool
			if err := q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM sqlite_schema WHERE name=? COLLATE NOCASE)`, object.Name).Scan(&occupied); err != nil {
				return core.NormalizeStorageError(err)
			}
			if occupied {
				return core.Fail("schema_invalid", "The instance health domain owns an unstamped storage object.", 500)
			}
		}
		return nil
	}
	if err := core.ValidateSchemaObjects(ctx, q, Domain, schema, exactDefinition); err != nil {
		return err
	}
	return validateOwnedObjects(ctx, q, len(schema)-1)
}

func exactDefinition(stored, canonical string) bool { return stored == canonical }

func validateOwnedObjects(ctx context.Context, q catalogReader, expected int) error {
	var count int
	if err := q.QueryRowContext(ctx, `SELECT count(*) FROM sqlite_schema
WHERE sql IS NOT NULL AND tbl_name COLLATE NOCASE IN
('instance_health_settings','instance_operators','instance_boots','instance_health_issues')`).Scan(&count); err != nil {
		return core.NormalizeStorageError(err)
	}
	// The creator lookup belongs to events, which also serves other domains.
	if count != expected {
		return core.Fail("schema_invalid", "The instance health domain has unexpected storage objects.", 500)
	}
	return nil
}
