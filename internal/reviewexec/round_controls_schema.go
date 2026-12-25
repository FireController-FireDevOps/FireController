package reviewexec

import (
	"context"

	"github.com/FireController-FireDevOps/FireController/internal/core"
)

// EnsureRoundSchema installs explicit additional-round accounting. It never
// derives grants or completion credit from existing execution/imported history.
func EnsureRoundSchema(ctx context.Context, store *core.Store) error {
	return store.EnsureSchemaVersion(ctx, "review_rounds", roundSchemaVersion, RoundSchemaSQL(), nil)
}

const roundSchemaVersion = 6

// RoundSchemaSQL preserves native completion authority and adds an independent
// ledger for explicitly credited external Hosted rounds.
func RoundSchemaSQL() []string {
	declarations := []string{
		`CREATE TABLE review_round_controls(
 project_id TEXT NOT NULL REFERENCES projects(id),pull_number INTEGER NOT NULL CHECK(pull_number BETWEEN 1 AND 2147483647),channel TEXT NOT NULL CHECK(channel IN ('cli','hosted')),
 revision INTEGER NOT NULL CHECK(revision>=1),epoch INTEGER NOT NULL CHECK(epoch>=1),grant_revision INTEGER NOT NULL CHECK(grant_revision>=1 AND grant_revision<=revision),
 closed INTEGER NOT NULL CHECK(closed IN (0,1)),minimum INTEGER NOT NULL CHECK(minimum BETWEEN 0 AND 9007199254740991),maximum INTEGER NOT NULL CHECK((maximum_unbounded=0 AND maximum BETWEEN 0 AND 9007199254740991 AND minimum<=maximum) OR (maximum_unbounded=1 AND maximum=0)),
 taper INTEGER NOT NULL CHECK(taper BETWEEN 1 AND 1000),used INTEGER NOT NULL CHECK(used BETWEEN 0 AND 9007199254740991 AND (maximum_unbounded=1 OR used<=maximum)),dry INTEGER NOT NULL CHECK(dry BETWEEN 0 AND used+initial_dry AND dry<=9007199254740991),tapered INTEGER NOT NULL CHECK(tapered IN (0,1)),
 initial_dry INTEGER NOT NULL CHECK(initial_dry BETWEEN 0 AND 1000),initially_tapered INTEGER NOT NULL CHECK(initially_tapered IN (0,1)),origin_source TEXT NOT NULL,origin_key TEXT NOT NULL,origin_sha256 TEXT NOT NULL,maximum_unbounded INTEGER NOT NULL CHECK(maximum_unbounded IN (0,1)),actor_id TEXT NOT NULL,created_at TEXT NOT NULL,updated_at TEXT NOT NULL,PRIMARY KEY(project_id,pull_number,channel),
 FOREIGN KEY(project_id,pull_number,channel,grant_revision,epoch) REFERENCES review_round_changes(project_id,pull_number,channel,revision,epoch) DEFERRABLE INITIALLY DEFERRED);`,
		`CREATE TABLE review_round_changes(
 project_id TEXT NOT NULL REFERENCES projects(id),pull_number INTEGER NOT NULL,channel TEXT NOT NULL CHECK(channel IN ('cli','hosted')),revision INTEGER NOT NULL CHECK(revision>=1),epoch INTEGER NOT NULL CHECK(epoch>=1),
 action TEXT NOT NULL CHECK(action IN ('grant','close','taper')),body_json TEXT NOT NULL,worker_id TEXT NOT NULL,
 PRIMARY KEY(project_id,pull_number,channel,revision),UNIQUE(project_id,pull_number,channel,revision,epoch));`,
		`CREATE TABLE review_round_operation_bindings(
 operation_id TEXT NOT NULL PRIMARY KEY REFERENCES review_operations(id),project_id TEXT NOT NULL,pull_number INTEGER NOT NULL,channel TEXT NOT NULL,epoch INTEGER NOT NULL,grant_revision INTEGER NOT NULL,
 UNIQUE(operation_id,project_id,pull_number,channel,epoch),FOREIGN KEY(project_id,pull_number,channel,grant_revision,epoch) REFERENCES review_round_changes(project_id,pull_number,channel,revision,epoch));`,
		`CREATE INDEX review_round_bindings_scope ON review_round_operation_bindings(project_id,pull_number,channel,epoch,operation_id);`,
		`CREATE TABLE review_round_completions(
 operation_id TEXT NOT NULL PRIMARY KEY,evidence_id TEXT NOT NULL UNIQUE REFERENCES review_execution_evidence(id),project_id TEXT NOT NULL,pull_number INTEGER NOT NULL,channel TEXT NOT NULL,epoch INTEGER NOT NULL,
 ordinal INTEGER NOT NULL CHECK(ordinal BETWEEN 1 AND 9007199254740991),accepted INTEGER NOT NULL CHECK(accepted BETWEEN 0 AND 100),completed_at TEXT NOT NULL,
 UNIQUE(project_id,pull_number,channel,epoch,ordinal),FOREIGN KEY(operation_id,project_id,pull_number,channel,epoch) REFERENCES review_round_operation_bindings(operation_id,project_id,pull_number,channel,epoch));`,
		`CREATE INDEX review_round_operations_scope ON review_operations(project_id,pull_number,channel,state,id);`,
	}
	return append(declarations, ExternalRoundCreditSchemaSQL()...)
}

// ExternalRoundCreditSchemaSQL describes the retained Hosted credit ledger.
func ExternalRoundCreditSchemaSQL() []string {
	return []string{
		`CREATE TABLE review_round_external_credits(
 batch_id TEXT NOT NULL PRIMARY KEY,project_id TEXT NOT NULL REFERENCES projects(id),pull_number INTEGER NOT NULL,channel TEXT NOT NULL CHECK(channel='hosted'),
 epoch INTEGER NOT NULL,revision INTEGER NOT NULL,ordinal INTEGER NOT NULL CHECK(ordinal BETWEEN 1 AND 9007199254740991),
 accepted INTEGER NOT NULL CHECK(accepted BETWEEN 0 AND 100),completed_at TEXT NOT NULL,
 UNIQUE(project_id,pull_number,channel,epoch,ordinal),FOREIGN KEY(project_id,pull_number,channel,revision,epoch) REFERENCES review_round_changes(project_id,pull_number,channel,revision,epoch));`,
		`CREATE TABLE review_round_external_members(
 project_id TEXT NOT NULL REFERENCES projects(id),run_id TEXT NOT NULL,batch_id TEXT NOT NULL REFERENCES review_round_external_credits(batch_id),PRIMARY KEY(project_id,run_id));`,
		`CREATE INDEX review_round_external_members_batch ON review_round_external_members(batch_id,run_id);`,
	}
}
