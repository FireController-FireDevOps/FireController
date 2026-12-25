package reviewexec

import (
	"context"
	"database/sql"

	"github.com/FireController-FireDevOps/FireController/internal/core"
)

const HostedReplyWaitDomain = "review_hosted_reply_waits"
const RetainedReviewSchemaVersion = 1

var retainedReviewSchema = []struct {
	domain  string
	objects []core.SchemaObject
}{
	{CLICaptureReleaseDomain, []core.SchemaObject{
		{Type: "table", Name: "review_cli_capture_releases", Table: "review_cli_capture_releases", SQL: `CREATE TABLE review_cli_capture_releases (attempt_id TEXT PRIMARY KEY REFERENCES review_execution_attempts(id),released_at TEXT NOT NULL)`},
	}},
	{HostedCaptureReleaseDomain, []core.SchemaObject{
		{Type: "table", Name: "review_hosted_capture_releases", Table: "review_hosted_capture_releases", SQL: `CREATE TABLE review_hosted_capture_releases (attempt_id TEXT NOT NULL,capture_sha256 TEXT NOT NULL,released_at TEXT NOT NULL,PRIMARY KEY(attempt_id,capture_sha256),FOREIGN KEY(attempt_id,capture_sha256) REFERENCES review_hosted_observations(attempt_id,capture_sha256))`},
	}},
	{HostedObservationPruneDomain, []core.SchemaObject{
		{Type: "table", Name: "review_hosted_observation_prunes", Table: "review_hosted_observation_prunes", SQL: `CREATE TABLE review_hosted_observation_prunes (attempt_id TEXT PRIMARY KEY REFERENCES review_execution_attempts(id),pruned_through INTEGER NOT NULL CHECK(pruned_through BETWEEN 1 AND 199),pruned_at TEXT NOT NULL)`},
	}},
	{HostedReplyWaitDomain, []core.SchemaObject{
		{Type: "table", Name: "review_hosted_reply_waits", Table: "review_hosted_reply_waits", SQL: `CREATE TABLE review_hosted_reply_waits (operation_id TEXT PRIMARY KEY REFERENCES review_operations(id),project_id TEXT NOT NULL,attempt_id TEXT NOT NULL,pull_number INTEGER NOT NULL,head_sha TEXT NOT NULL,capability_fingerprint TEXT NOT NULL,generation INTEGER NOT NULL CHECK(generation>=0),state TEXT NOT NULL CHECK(state IN ('waiting','replied','expired','abandoned','superseded')),checks INTEGER NOT NULL CHECK(checks>=0),next_check_at TEXT NOT NULL,deadline_at TEXT NOT NULL,replacement_operation_id TEXT NOT NULL DEFAULT '',outcome TEXT NOT NULL DEFAULT '',updated_at TEXT NOT NULL)`},
		{Type: "index", Name: "review_hosted_reply_waits_pull", Table: "review_hosted_reply_waits", SQL: `CREATE INDEX review_hosted_reply_waits_pull ON review_hosted_reply_waits(project_id,pull_number,state)`},
		{Type: "index", Name: "review_hosted_reply_waits_replacement", Table: "review_hosted_reply_waits", SQL: `CREATE INDEX review_hosted_reply_waits_replacement ON review_hosted_reply_waits(replacement_operation_id)`},
	}},
	{HostedUnreadReleaseDomain, []core.SchemaObject{
		{Type: "table", Name: "review_hosted_unread_releases", Table: "review_hosted_unread_releases", SQL: `CREATE TABLE review_hosted_unread_releases (attempt_id TEXT PRIMARY KEY REFERENCES review_execution_attempts(id),project_id TEXT NOT NULL REFERENCES projects(id),operation_id TEXT NOT NULL UNIQUE REFERENCES review_operations(id),reason TEXT NOT NULL CHECK(length(CAST(reason AS BLOB)) BETWEEN 1 AND 1024),actor_id TEXT NOT NULL,released_at TEXT NOT NULL)`},
	}},
}

func EnsureRetainedReviewSchema(ctx context.Context, store *core.Store) error {
	for _, owner := range retainedReviewSchema {
		if err := store.EnsureCurrentSchema(ctx, owner.domain, RetainedReviewSchemaVersion, owner.objects, matchExecutionDDL, nil); err != nil {
			return err
		}
	}
	return nil
}

func ValidateRetainedReviewCatalog(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, versions map[string]int) error {
	for _, owner := range retainedReviewSchema {
		version := versions[owner.domain]
		if version != 0 && version != RetainedReviewSchemaVersion {
			return core.Fail("schema_invalid", "The "+owner.domain+" schema version is unsupported.", 500)
		}
		if version == 0 {
			for _, object := range owner.objects {
				var present bool
				if err := q.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM sqlite_schema WHERE name=? COLLATE NOCASE)", object.Name).Scan(&present); err != nil {
					return err
				}
				if present {
					return core.Fail("schema_invalid", "An unstamped "+owner.domain+" schema already has storage objects.", 500)
				}
			}
			continue
		}
		if err := core.ValidateSchemaObjects(ctx, q, owner.domain, owner.objects, matchExecutionDDL); err != nil {
			return err
		}
	}
	return nil
}
