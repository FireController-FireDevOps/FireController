package reviewexec

import (
	"context"
	"database/sql"
	"strings"

	"github.com/FireController-FireDevOps/FireController/internal/adoptionholds"
	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/reviews"
)

const ReviewObservedEventIndexDomain = "review_observed_event_index"
const ReviewObservedEventIndexSQL = `CREATE INDEX review_observed_event_owner ON events(project_id,resource_id,revision) WHERE event_type='review.observed'`

var executionCurrentSchema = []core.SchemaObject{
	{Type: "table", Name: "review_execution_config", Table: "review_execution_config", SQL: `CREATE TABLE review_execution_config(project_id TEXT NOT NULL REFERENCES projects(id),revision INTEGER NOT NULL CHECK(revision>0),body_json TEXT NOT NULL,PRIMARY KEY(project_id,revision))`},
	{Type: "table", Name: "review_operations", Table: "review_operations", SQL: `CREATE TABLE review_operations(id TEXT PRIMARY KEY,project_id TEXT NOT NULL REFERENCES projects(id),actor_id TEXT NOT NULL,worker_id TEXT NOT NULL,configuration_revision INTEGER NOT NULL,pull_number INTEGER NOT NULL,channel TEXT NOT NULL,head_sha TEXT NOT NULL,state TEXT NOT NULL,revision INTEGER NOT NULL,reason TEXT NOT NULL,attempt_id TEXT NOT NULL,created_at TEXT NOT NULL,updated_at TEXT NOT NULL, capability_fingerprint TEXT NOT NULL DEFAULT '', policy_revision INTEGER NOT NULL DEFAULT 0, allow_out_of_order INTEGER NOT NULL DEFAULT 0 CHECK(allow_out_of_order IN (0,1)), override_file_limit INTEGER NOT NULL DEFAULT 0 CHECK(override_file_limit IN (0,1)), intent_predecessor_id TEXT REFERENCES review_operations(id),FOREIGN KEY(project_id,configuration_revision) REFERENCES review_execution_config(project_id,revision))`},
	{Type: "table", Name: "review_execution_attempts", Table: "review_execution_attempts", SQL: `CREATE TABLE "review_execution_attempts"(id TEXT PRIMARY KEY,operation_id TEXT NOT NULL REFERENCES review_operations(id),project_id TEXT NOT NULL REFERENCES projects(id),provider TEXT NOT NULL,account TEXT NOT NULL,state TEXT NOT NULL,revision INTEGER NOT NULL,anchor_json TEXT NOT NULL,intent TEXT NOT NULL,external_id TEXT NOT NULL)`},
	{Type: "table", Name: "review_execution_reservations", Table: "review_execution_reservations", SQL: `CREATE TABLE "review_execution_reservations"(provider TEXT NOT NULL,repository_id INTEGER NOT NULL,pull_number INTEGER NOT NULL,action_class TEXT NOT NULL,account TEXT NOT NULL,attempt_id TEXT NOT NULL UNIQUE REFERENCES review_execution_attempts(id), execution_ended_at TEXT NOT NULL DEFAULT '',PRIMARY KEY(provider,repository_id,pull_number,action_class))`},
	{Type: "table", Name: "review_execution_transitions", Table: "review_execution_transitions", SQL: `CREATE TABLE review_execution_transitions(attempt_id TEXT NOT NULL REFERENCES review_execution_attempts(id),revision INTEGER NOT NULL,state TEXT NOT NULL,reason TEXT NOT NULL,external_id TEXT NOT NULL,created_at TEXT NOT NULL, source_refusal_json TEXT NOT NULL DEFAULT 'null' CHECK(length(CAST(source_refusal_json AS BLOB))<=512),PRIMARY KEY(attempt_id,revision))`},
	{Type: "table", Name: "review_cli_preflight", Table: "review_cli_preflight", SQL: `CREATE TABLE review_cli_preflight(attempt_id TEXT PRIMARY KEY REFERENCES review_execution_attempts(id),project_id TEXT NOT NULL REFERENCES projects(id),body_json TEXT NOT NULL)`},
	{Type: "table", Name: "review_hosted_preflight", Table: "review_hosted_preflight", SQL: `CREATE TABLE review_hosted_preflight(attempt_id TEXT PRIMARY KEY REFERENCES review_execution_attempts(id),project_id TEXT NOT NULL REFERENCES projects(id),body_json TEXT NOT NULL)`},
	{Type: "table", Name: "review_hosted_allowance_queries", Table: "review_hosted_allowance_queries", SQL: `CREATE TABLE review_hosted_allowance_queries(id TEXT PRIMARY KEY,project_id TEXT NOT NULL REFERENCES projects(id),attempt_id TEXT NOT NULL UNIQUE REFERENCES review_execution_attempts(id),operation_id TEXT NOT NULL REFERENCES review_operations(id),capability_fingerprint TEXT NOT NULL,revision INTEGER NOT NULL CHECK(revision IN (1,2)),body_json TEXT NOT NULL)`},
	{Type: "table", Name: "review_operation_waits", Table: "review_operation_waits", SQL: `CREATE TABLE review_operation_waits(operation_id TEXT PRIMARY KEY REFERENCES review_operations(id),baseline_attempt_id TEXT REFERENCES review_execution_attempts(id),retry_not_before TEXT NOT NULL DEFAULT '',paused INTEGER NOT NULL DEFAULT 0 CHECK(paused IN(0,1)),CHECK((baseline_attempt_id IS NULL AND retry_not_before='') OR (baseline_attempt_id IS NOT NULL AND retry_not_before<>'')))`},
	{Type: "index", Name: "review_operations_pending", Table: "review_operations", SQL: `CREATE INDEX review_operations_pending ON review_operations(state,created_at,id)`},
	{Type: "index", Name: "review_operations_completed_comparison", Table: "review_operations", SQL: `CREATE INDEX review_operations_completed_comparison ON review_operations(project_id,channel,pull_number,id) WHERE state='completed'`},
	{Type: "index", Name: "review_attempts_operation", Table: "review_execution_attempts", SQL: `CREATE INDEX review_attempts_operation ON review_execution_attempts(operation_id,id)`},
	{Type: "index", Name: "review_attempts_live_operation", Table: "review_execution_attempts", SQL: `CREATE UNIQUE INDEX review_attempts_live_operation ON review_execution_attempts(operation_id) WHERE state IN ('preparing','posting','active','uncertain')`},
	{Type: "index", Name: "review_reservations_hosted_account_repository", Table: "review_execution_reservations", SQL: `CREATE UNIQUE INDEX review_reservations_hosted_account_repository ON review_execution_reservations(provider,account,repository_id,action_class) WHERE action_class='hosted'`},
	{Type: "index", Name: "review_reservations_cli_live", Table: "review_execution_reservations", SQL: `CREATE INDEX review_reservations_cli_live ON review_execution_reservations(provider,account) WHERE action_class='cli' AND execution_ended_at=''`},
}

var executionCurrentIndexes = []core.SchemaObject{
	{Type: "index", Name: "review_operations_listing", Table: "review_operations", SQL: `CREATE INDEX review_operations_listing ON review_operations(project_id,created_at DESC,id DESC)`},
	{Type: "index", Name: "review_waits_live_retry", Table: "review_operation_waits", SQL: `CREATE INDEX review_waits_live_retry ON review_operation_waits(rtrim(retry_not_before,'Z') DESC,operation_id,baseline_attempt_id) WHERE retry_not_before<>''`},
	{Type: "index", Name: "review_transitions_exhaustion_time", Table: "review_execution_transitions", SQL: `CREATE INDEX review_transitions_exhaustion_time ON review_execution_transitions(rtrim(created_at,'Z') DESC,attempt_id,revision) WHERE state='held' AND reason='allowance_exhausted'`},
	{Type: "index", Name: "review_transitions_exhaustion_attempt", Table: "review_execution_transitions", SQL: `CREATE INDEX review_transitions_exhaustion_attempt ON review_execution_transitions(attempt_id,rtrim(created_at,'Z')) WHERE state='held' AND reason='allowance_exhausted'`},
	{Type: "index", Name: "review_operations_draft_probe", Table: "review_operations", SQL: `CREATE INDEX review_operations_draft_probe ON review_operations(id) WHERE state='queued' AND channel='cli' AND reason='cli_draft_wait'`},
}

func EnsureSchema(ctx context.Context, store *core.Store) error {
	if err := reviews.EnsureQueueMembershipSchema(ctx, store); err != nil {
		return err
	}
	if err := EnsurePolicySchema(ctx, store); err != nil {
		return err
	}
	if err := store.EnsureCurrentSchema(ctx, "review_execution", 12, executionCurrentSchema, matchExecutionDDL, nil); err != nil {
		return err
	}
	// The execution transition definition includes the current source refusal
	// payload column. The separate marker records its supported vocabulary.
	if err := store.EnsureCurrentSchema(ctx, "review_source_refusals", 4, nil, matchExecutionDDL, nil); err != nil {
		return err
	}
	if err := store.EnsureCurrentSchema(ctx, "review_execution_indexes", 4, executionCurrentIndexes, matchExecutionDDL, nil); err != nil {
		return err
	}
	// Retention deletion probes each transaction's bounded owner set, not
	// the project's full retained event stream.
	if err := store.EnsureSchema(ctx, ReviewObservedEventIndexDomain, []string{ReviewObservedEventIndexSQL}); err != nil {
		return err
	}
	if err := EnsureEvidenceSchema(ctx, store); err != nil {
		return err
	}
	if err := EnsureAdjudicationSchema(ctx, store); err != nil {
		return err
	}
	if err := EnsureSourceRefreshSchema(ctx, store); err != nil {
		return err
	}
	if err := EnsureCheckpointSchema(ctx, store); err != nil {
		return err
	}
	if err := ensureComparisonSchema(ctx, store); err != nil {
		return err
	}
	if err := EnsureRoundSchema(ctx, store); err != nil {
		return err
	}
	if err := ensureRoundAdoptionSchema(ctx, store); err != nil {
		return err
	}
	if err := adoptionholds.EnsureSchema(ctx, store); err != nil {
		return err
	}
	if err := ensureRoutePolicySchema(ctx, store); err != nil {
		return err
	}
	if err := EnsureSelectionSchema(ctx, store); err != nil {
		return err
	}
	if err := EnsureFrontSchema(ctx, store); err != nil {
		return err
	}
	if err := sourceRetrySchema(ctx, store); err != nil {
		return err
	}
	if err := ensureIntentRebindingSchema(ctx, store); err != nil {
		return err
	}
	if err := store.EnsureSchema(ctx, "review_queue_priority", []string{reviews.QueuePrioritySchema}); err != nil {
		return err
	}
	if err := EnsureSchedulingSchema(ctx, store); err != nil {
		return err
	}
	if err := ensureDecisionHistorySchema(ctx, store); err != nil {
		return err
	}
	if err := hostedContinuationSchema(ctx, store); err != nil {
		return err
	}
	return EnsureRetainedReviewSchema(ctx, store)
}

func matchExecutionDDL(actual, expected string) bool {
	return strings.TrimSpace(actual) == strings.TrimSpace(expected)
}

func ValidateExecutionCatalog(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}) error {
	if err := core.ValidateSchemaObjects(ctx, q, "review_execution", executionCurrentSchema, matchExecutionDDL); err != nil {
		return err
	}
	return core.ValidateSchemaObjects(ctx, q, "review_execution_indexes", executionCurrentIndexes, matchExecutionDDL)
}
