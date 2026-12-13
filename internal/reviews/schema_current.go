package reviews

import (
	"context"
	"strings"

	"github.com/benhook1013/FireController/internal/core"
)

// ReviewRetirementOwnershipSchemaVersion is a current-only layout boundary.
// Earlier backups remain inspectable; admission must not infer prior ownership.
const ReviewRetirementOwnershipSchemaVersion = 18

const retirementOwnershipColumnSQL = " delivery_owned INTEGER NOT NULL CHECK (delivery_owned IN (0,1)),\n"

// ValidateTopologyV17Schema retains exact physical validation for old backups.
func ValidateTopologyV17Schema(ctx context.Context, q HistoryQuery, storedSelection bool) error {
	objects := make([]core.SchemaObject, 0, len(reviewsCurrentSchema)-1)
	for _, object := range reviewsCurrentSchema {
		switch object.Name {
		case "review_queue_pulls":
			// The exact old view inventory has no queue-order projection.
			continue
		case "review_retired_versions":
			object.SQL = strings.Replace(object.SQL, retirementOwnershipColumnSQL, "", 1)
		case "review_pull_versions":
			if storedSelection {
				object.SQL = HistorySchemaSQLWithStoredSelection()[0]
			}
		case "review_pulls":
			if storedSelection {
				object.SQL = strings.ReplaceAll(object.SQL, deliverySelectedInView, "v.delivery_selected")
			}
		}
		objects = append(objects, object)
	}
	return core.ValidateSchemaObjects(ctx, q, "reviews", objects, sameDDL)
}

// ValidateCurrentSchema checks the current layout for startup and backup reads.
func ValidateCurrentSchema(ctx context.Context, q HistoryQuery) error {
	return core.ValidateSchemaObjects(ctx, q, "reviews", reviewsCurrentSchema, sameDDL)
}

var reviewsCurrentSchema = []core.SchemaObject{
	{Type: "table", Name: "review_attempt_memberships", Table: "review_attempt_memberships", SQL: `CREATE TABLE review_attempt_memberships (
 project_id TEXT NOT NULL,
 source TEXT NOT NULL,
 source_attempt_id TEXT NOT NULL,
 start_revision INTEGER NOT NULL CHECK (start_revision >= 1),
 end_revision INTEGER CHECK (end_revision IS NULL OR end_revision > start_revision),
 version_revision INTEGER NOT NULL CHECK (version_revision >= 1 AND version_revision <= start_revision),
 pull_number INTEGER NOT NULL CHECK (pull_number > 0 AND pull_number <= 2147483647),
 position INTEGER NOT NULL CHECK (position >= 0),
 PRIMARY KEY (project_id,source,source_attempt_id,start_revision),
 UNIQUE (project_id,source,source_attempt_id,start_revision,pull_number,position),
 FOREIGN KEY (project_id,start_revision) REFERENCES review_snapshots(project_id,revision) ON UPDATE NO ACTION ON DELETE NO ACTION,
 FOREIGN KEY (project_id,end_revision) REFERENCES review_snapshots(project_id,revision) ON UPDATE NO ACTION ON DELETE NO ACTION,
 FOREIGN KEY (project_id,source,source_attempt_id,version_revision,pull_number) REFERENCES review_attempt_versions(project_id,source,source_attempt_id,version_revision,pull_number) ON UPDATE NO ACTION ON DELETE NO ACTION
)`},
	{Type: "table", Name: "review_attempt_versions", Table: "review_attempt_versions", SQL: `CREATE TABLE review_attempt_versions (
 project_id TEXT NOT NULL,
 source TEXT NOT NULL,
 source_attempt_id TEXT NOT NULL,
 version_revision INTEGER NOT NULL CHECK (version_revision >= 1),
 pull_number INTEGER NOT NULL CHECK (pull_number > 0 AND pull_number <= 2147483647),
 channel TEXT NOT NULL,
 head_sha TEXT NOT NULL,
 state TEXT NOT NULL,
 started_at TEXT NOT NULL,
 finished_at TEXT NOT NULL,
 duration_seconds INTEGER CHECK (duration_seconds IS NULL OR duration_seconds >= 0),
 source_run_id TEXT NOT NULL,
 trigger_id TEXT NOT NULL,
 provider_review_id TEXT NOT NULL, reason TEXT NOT NULL DEFAULT '' CHECK (length(CAST(reason AS BLOB)) <= 128),
 PRIMARY KEY (project_id,source,source_attempt_id,version_revision),
 UNIQUE (project_id,source,source_attempt_id,version_revision,pull_number),
 FOREIGN KEY (project_id,version_revision) REFERENCES review_snapshots(project_id,revision) ON UPDATE NO ACTION ON DELETE NO ACTION
)`},
	{Type: "table", Name: "review_current_attempt_order", Table: "review_current_attempt_order", SQL: `CREATE TABLE review_current_attempt_order (
 project_id TEXT NOT NULL,
 source TEXT NOT NULL,
 source_attempt_id TEXT NOT NULL,
 pull_number INTEGER NOT NULL,
 channel TEXT NOT NULL,
 sort_key TEXT NOT NULL,
 position INTEGER NOT NULL CHECK(position>=0),
 PRIMARY KEY(project_id,source,source_attempt_id),
 FOREIGN KEY(project_id,source,source_attempt_id) REFERENCES review_current_attempts(project_id,source,source_attempt_id) ON DELETE CASCADE
)`},
	{Type: "table", Name: "review_current_attempts", Table: "review_current_attempts", SQL: `CREATE TABLE review_current_attempts (
 project_id TEXT NOT NULL,
 source TEXT NOT NULL,
 source_attempt_id TEXT NOT NULL,
 start_revision INTEGER NOT NULL CHECK (start_revision >= 1),
 pull_number INTEGER NOT NULL CHECK (pull_number > 0 AND pull_number <= 2147483647),
 position INTEGER NOT NULL CHECK (position >= 0),
 PRIMARY KEY (project_id,source,source_attempt_id),
 UNIQUE (project_id,pull_number,position),
 FOREIGN KEY (project_id,source,source_attempt_id,start_revision,pull_number,position) REFERENCES review_attempt_memberships(project_id,source,source_attempt_id,start_revision,pull_number,position) ON UPDATE NO ACTION ON DELETE NO ACTION
)`},
	{Type: "table", Name: "review_current_pulls", Table: "review_current_pulls", SQL: `CREATE TABLE review_current_pulls (
 project_id TEXT NOT NULL,
 number INTEGER NOT NULL CHECK (number > 0 AND number <= 2147483647),
 start_revision INTEGER NOT NULL CHECK (start_revision >= 1),
 position INTEGER NOT NULL CHECK (position >= 0),
 PRIMARY KEY (project_id,number),
 UNIQUE (project_id,position),
 FOREIGN KEY (project_id,number,start_revision,position) REFERENCES review_pull_memberships(project_id,number,start_revision,position) ON UPDATE NO ACTION ON DELETE NO ACTION
)`},
	{Type: "table", Name: "review_current_retired", Table: "review_current_retired", SQL: `CREATE TABLE review_current_retired (
 project_id TEXT NOT NULL,
 number INTEGER NOT NULL CHECK (number > 0 AND number <= 2147483647),
 start_revision INTEGER NOT NULL CHECK (start_revision >= 1),
 position INTEGER NOT NULL CHECK (position >= 0),
 PRIMARY KEY (project_id,number),
 UNIQUE (project_id,position),
 FOREIGN KEY (project_id,number,start_revision,position) REFERENCES review_retired_memberships(project_id,number,start_revision,position) ON UPDATE NO ACTION ON DELETE NO ACTION
)`},
	{Type: "table", Name: "review_current_run_order", Table: "review_current_run_order", SQL: `CREATE TABLE review_current_run_order (
 project_id TEXT NOT NULL,
 id TEXT NOT NULL,
 pull_number INTEGER NOT NULL,
 channel TEXT NOT NULL,
 outcome TEXT NOT NULL,
 finalized INTEGER NOT NULL CHECK(finalized IN(0,1)),
 run_order INTEGER NOT NULL CHECK(run_order>=0),
 PRIMARY KEY(project_id,id),
 FOREIGN KEY(project_id,id) REFERENCES review_current_runs(project_id,id) ON DELETE CASCADE
)`},
	{Type: "table", Name: "review_current_runs", Table: "review_current_runs", SQL: `CREATE TABLE review_current_runs (
 project_id TEXT NOT NULL,
 id TEXT NOT NULL,
 start_revision INTEGER NOT NULL CHECK (start_revision >= 1),
 pull_number INTEGER NOT NULL CHECK (pull_number > 0 AND pull_number <= 2147483647),
 run_order INTEGER NOT NULL CHECK (run_order >= 0),
 PRIMARY KEY (project_id,id),
 UNIQUE (project_id,pull_number,run_order),
 FOREIGN KEY (project_id,id,start_revision,pull_number,run_order) REFERENCES review_run_memberships(project_id,id,start_revision,pull_number,run_order) ON UPDATE NO ACTION ON DELETE NO ACTION
)`},
	{Type: "table", Name: "review_current_totals", Table: "review_current_totals", SQL: `CREATE TABLE review_current_totals (
 project_id TEXT NOT NULL,
 pull_number INTEGER NOT NULL,
 run_count INTEGER NOT NULL CHECK(run_count>=0),
 attempt_count INTEGER NOT NULL CHECK(attempt_count>=0),
 incomplete_run_count INTEGER NOT NULL CHECK(incomplete_run_count>=0 AND incomplete_run_count<=run_count), hosted_run_count INTEGER NOT NULL DEFAULT 0 CHECK(hosted_run_count>=0), cli_run_count INTEGER NOT NULL DEFAULT 0 CHECK(cli_run_count>=0), subagent_run_count INTEGER NOT NULL DEFAULT 0 CHECK(subagent_run_count>=0), manual_run_count INTEGER NOT NULL DEFAULT 0 CHECK(manual_run_count>=0),
 PRIMARY KEY(project_id,pull_number),
 FOREIGN KEY(project_id,pull_number) REFERENCES review_current_pulls(project_id,number) ON DELETE CASCADE
)`},
	{Type: "table", Name: "review_finding_texts", Table: "review_finding_texts", SQL: `CREATE TABLE review_finding_texts (
 project_id TEXT NOT NULL,
 run_id TEXT NOT NULL,
 source_finding_id TEXT NOT NULL,
 text_revision INTEGER NOT NULL CHECK (text_revision >= 1),
 title TEXT NOT NULL,
 detail TEXT NOT NULL,
 severity TEXT NOT NULL,
 PRIMARY KEY (project_id,run_id,source_finding_id,text_revision)
)`},
	{Type: "table", Name: "review_finding_versions", Table: "review_finding_versions", SQL: `CREATE TABLE review_finding_versions (
 project_id TEXT NOT NULL,
 run_id TEXT NOT NULL,
 run_version_revision INTEGER NOT NULL CHECK (run_version_revision >= 1),
 pull_number INTEGER NOT NULL CHECK (pull_number > 0 AND pull_number <= 2147483647),
 position INTEGER NOT NULL CHECK (position >= 0),
 source_finding_id TEXT NOT NULL,
 text_revision INTEGER NOT NULL CHECK (text_revision >= 1 AND text_revision <= run_version_revision),
 disposition TEXT NOT NULL,
 decision_reason TEXT NOT NULL,
 actor TEXT NOT NULL,
 decided_at TEXT NOT NULL,
 fix_sha TEXT NOT NULL,
 proof_note TEXT NOT NULL,
 resolved_at TEXT NOT NULL,
 route_json TEXT NOT NULL DEFAULT 'null',
 operational_proof_json TEXT NOT NULL DEFAULT 'null',
 PRIMARY KEY (project_id,run_id,run_version_revision,source_finding_id),
 UNIQUE (project_id,run_id,run_version_revision,position),
 FOREIGN KEY (project_id,run_id,run_version_revision,pull_number) REFERENCES review_run_versions(project_id,id,version_revision,pull_number) ON UPDATE NO ACTION ON DELETE NO ACTION,
 FOREIGN KEY (project_id,run_id,source_finding_id,text_revision) REFERENCES review_finding_texts(project_id,run_id,source_finding_id,text_revision) ON UPDATE NO ACTION ON DELETE NO ACTION
)`},
	{Type: "table", Name: "review_hosted_discovery_state", Table: "review_hosted_discovery_state", SQL: `CREATE TABLE review_hosted_discovery_state (
 project_id TEXT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
 repository_id INTEGER NOT NULL CHECK(repository_id>0),
 pull_number INTEGER NOT NULL CHECK(pull_number>0 AND pull_number<=2147483647),
 cutoff_at TEXT NOT NULL,
 initialized_at TEXT NOT NULL,
 PRIMARY KEY(project_id,pull_number)
)`},
	{Type: "table", Name: "review_pull_memberships", Table: "review_pull_memberships", SQL: `CREATE TABLE review_pull_memberships (
 project_id TEXT NOT NULL,
 number INTEGER NOT NULL CHECK (number > 0 AND number <= 2147483647),
 start_revision INTEGER NOT NULL CHECK (start_revision >= 1),
 end_revision INTEGER CHECK (end_revision IS NULL OR end_revision > start_revision),
 version_revision INTEGER NOT NULL CHECK (version_revision >= 1 AND version_revision <= start_revision),
 position INTEGER NOT NULL CHECK (position >= 0),
 PRIMARY KEY (project_id,number,start_revision),
 UNIQUE (project_id,number,start_revision,position),
 FOREIGN KEY (project_id,start_revision) REFERENCES review_snapshots(project_id,revision) ON UPDATE NO ACTION ON DELETE NO ACTION,
 FOREIGN KEY (project_id,end_revision) REFERENCES review_snapshots(project_id,revision) ON UPDATE NO ACTION ON DELETE NO ACTION,
 FOREIGN KEY (project_id,number,version_revision) REFERENCES review_pull_versions(project_id,number,version_revision) ON UPDATE NO ACTION ON DELETE NO ACTION
)`},
	{Type: "table", Name: "review_pull_versions", Table: "review_pull_versions", SQL: `CREATE TABLE review_pull_versions (
 project_id TEXT NOT NULL,
 number INTEGER NOT NULL CHECK (number > 0 AND number <= 2147483647),
 version_revision INTEGER NOT NULL CHECK (version_revision >= 1),
 title TEXT NOT NULL,
 state TEXT NOT NULL,
 head_sha TEXT NOT NULL,
 base_ref TEXT NOT NULL,
 base_sha TEXT NOT NULL,
 ci_state TEXT NOT NULL,
 mergeability TEXT NOT NULL,
 complete INTEGER NOT NULL CHECK (complete IN (0,1)),
 run_count INTEGER NOT NULL CHECK (run_count >= 0),
 attempt_count INTEGER NOT NULL CHECK (attempt_count >= 0),
 recent_runs_json TEXT NOT NULL,
 latest_attempts_json TEXT NOT NULL, metadata_json TEXT NOT NULL DEFAULT '{}' CHECK (length(CAST(metadata_json AS BLOB)) <= 4096),
 PRIMARY KEY (project_id,number,version_revision),
 FOREIGN KEY (project_id,version_revision) REFERENCES review_snapshots(project_id,revision) ON UPDATE NO ACTION ON DELETE NO ACTION
)`},
	{Type: "table", Name: "review_retired_memberships", Table: "review_retired_memberships", SQL: `CREATE TABLE review_retired_memberships (
 project_id TEXT NOT NULL,
 number INTEGER NOT NULL CHECK (number > 0 AND number <= 2147483647),
 start_revision INTEGER NOT NULL CHECK (start_revision >= 1),
 end_revision INTEGER CHECK (end_revision IS NULL OR end_revision > start_revision),
 version_revision INTEGER NOT NULL CHECK (version_revision >= 1 AND version_revision <= start_revision),
 position INTEGER NOT NULL CHECK (position >= 0),
 PRIMARY KEY (project_id,number,start_revision),
 UNIQUE (project_id,number,start_revision,position),
 FOREIGN KEY (project_id,start_revision) REFERENCES review_snapshots(project_id,revision) ON UPDATE NO ACTION ON DELETE NO ACTION,
 FOREIGN KEY (project_id,end_revision) REFERENCES review_snapshots(project_id,revision) ON UPDATE NO ACTION ON DELETE NO ACTION,
 FOREIGN KEY (project_id,number,version_revision) REFERENCES review_retired_versions(project_id,number,version_revision) ON UPDATE NO ACTION ON DELETE NO ACTION
)`},
	{Type: "table", Name: "review_retired_versions", Table: "review_retired_versions", SQL: `CREATE TABLE review_retired_versions (
 project_id TEXT NOT NULL,
 number INTEGER NOT NULL CHECK (number > 0 AND number <= 2147483647),
 version_revision INTEGER NOT NULL CHECK (version_revision >= 1),
 reason TEXT NOT NULL CHECK (reason IN ('superseded','defunct')),
` + retirementOwnershipColumnSQL + ` PRIMARY KEY (project_id,number,version_revision),
 FOREIGN KEY (project_id,version_revision) REFERENCES review_snapshots(project_id,revision) ON UPDATE NO ACTION ON DELETE NO ACTION
)`},
	{Type: "table", Name: "review_run_memberships", Table: "review_run_memberships", SQL: `CREATE TABLE review_run_memberships (
 project_id TEXT NOT NULL,
 id TEXT NOT NULL,
 start_revision INTEGER NOT NULL CHECK (start_revision >= 1),
 end_revision INTEGER CHECK (end_revision IS NULL OR end_revision > start_revision),
 version_revision INTEGER NOT NULL CHECK (version_revision >= 1 AND version_revision <= start_revision),
 pull_number INTEGER NOT NULL CHECK (pull_number > 0 AND pull_number <= 2147483647),
 run_order INTEGER NOT NULL CHECK (run_order >= 0),
 PRIMARY KEY (project_id,id,start_revision),
 UNIQUE (project_id,id,start_revision,pull_number,run_order),
 FOREIGN KEY (project_id,start_revision) REFERENCES review_snapshots(project_id,revision) ON UPDATE NO ACTION ON DELETE NO ACTION,
 FOREIGN KEY (project_id,end_revision) REFERENCES review_snapshots(project_id,revision) ON UPDATE NO ACTION ON DELETE NO ACTION,
 FOREIGN KEY (project_id,id,version_revision,pull_number) REFERENCES review_run_versions(project_id,id,version_revision,pull_number) ON UPDATE NO ACTION ON DELETE NO ACTION
)`},
	{Type: "table", Name: "review_run_versions", Table: "review_run_versions", SQL: `CREATE TABLE review_run_versions (
 project_id TEXT NOT NULL,
 id TEXT NOT NULL,
 version_revision INTEGER NOT NULL CHECK (version_revision >= 1),
 pull_number INTEGER NOT NULL CHECK (pull_number > 0 AND pull_number <= 2147483647),
 source TEXT NOT NULL,
 source_run_id TEXT NOT NULL,
 channel TEXT NOT NULL,
 head_sha TEXT NOT NULL,
 reviewer TEXT NOT NULL,
 scope TEXT NOT NULL,
 outcome TEXT NOT NULL,
 attributable INTEGER NOT NULL CHECK (attributable IN (0,1)),
 complete INTEGER NOT NULL CHECK (complete IN (0,1)),
 started_at TEXT NOT NULL,
 finished_at TEXT NOT NULL,
 found INTEGER NOT NULL CHECK (found >= 0),
 accepted INTEGER NOT NULL CHECK (accepted >= 0),
 routed INTEGER NOT NULL CHECK (routed >= 0),
 finalized INTEGER NOT NULL CHECK (finalized IN (0,1)),
 fixed INTEGER NOT NULL CHECK (fixed >= 0),
 coverage_limits_json TEXT NOT NULL,
 PRIMARY KEY (project_id,id,version_revision),
 UNIQUE (project_id,source,source_run_id,version_revision),
 UNIQUE (project_id,id,version_revision,pull_number),
 FOREIGN KEY (project_id,version_revision) REFERENCES review_snapshots(project_id,revision) ON UPDATE NO ACTION ON DELETE NO ACTION
)`},
	{Type: "table", Name: "review_size_completions", Table: "review_size_completions", SQL: `CREATE TABLE review_size_completions (
 project_id TEXT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
 pull_number INTEGER NOT NULL CHECK(typeof(pull_number)='integer' AND pull_number BETWEEN 1 AND 2147483647),
 start_revision INTEGER NOT NULL CHECK(typeof(start_revision)='integer' AND start_revision>=1),
 end_revision INTEGER CHECK(end_revision IS NULL OR (typeof(end_revision)='integer' AND end_revision>start_revision)),
 completed_count INTEGER NOT NULL CHECK(typeof(completed_count)='integer' AND completed_count>=0),
 PRIMARY KEY(project_id,pull_number,start_revision)
)`},
	{Type: "table", Name: "review_snapshots", Table: "review_snapshots", SQL: `CREATE TABLE review_snapshots (
 project_id TEXT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
 snapshot_id TEXT NOT NULL,
 revision INTEGER NOT NULL CHECK (revision >= 1),
 repository_id INTEGER NOT NULL CHECK (repository_id > 0),
 source TEXT NOT NULL,
 observed_at TEXT NOT NULL,
 recorded_at TEXT NOT NULL,
 payload_sha256 TEXT NOT NULL,
 PRIMARY KEY (project_id, snapshot_id),
 UNIQUE (project_id, revision)
)`},
	{Type: "table", Name: "review_topology_claims", Table: "review_topology_claims", SQL: `CREATE TABLE review_topology_claims (
 project_id TEXT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
 kind TEXT NOT NULL CHECK(kind IN ('head','delivery','all_head')),
 repository_id INTEGER NOT NULL CHECK(typeof(repository_id)='integer' AND ((kind IN ('head','all_head') AND repository_id>0) OR (kind='delivery' AND repository_id=0))),
 ref TEXT NOT NULL CHECK(typeof(ref)='text' AND length(CAST(ref AS BLOB)) BETWEEN 1 AND 255),
 start_revision INTEGER NOT NULL CHECK(typeof(start_revision)='integer' AND start_revision>=1),
 end_revision INTEGER CHECK(end_revision IS NULL OR (typeof(end_revision)='integer' AND end_revision>start_revision)),
 claims INTEGER NOT NULL CHECK(typeof(claims)='integer' AND claims BETWEEN 1 AND 2147483647),
 sum_open_pull_numbers INTEGER NOT NULL CHECK(typeof(sum_open_pull_numbers)='integer' AND sum_open_pull_numbers BETWEEN 0 AND 2305843008139952128 AND sum_open_pull_numbers<=claims*2147483647 AND (kind='head' OR (kind='all_head' AND sum_open_pull_numbers>=claims) OR (kind='delivery' AND sum_open_pull_numbers=0))),
 PRIMARY KEY(project_id,kind,repository_id,ref,start_revision)
)`},
	{Type: "table", Name: "review_workspace", Table: "review_workspace", SQL: `CREATE TABLE review_workspace (
 project_id TEXT PRIMARY KEY REFERENCES projects(id) ON DELETE CASCADE,
 revision INTEGER NOT NULL CHECK (revision >= 1),
 snapshot_id TEXT NOT NULL,
 FOREIGN KEY (project_id, snapshot_id) REFERENCES review_snapshots(project_id, snapshot_id)
)`},
	{Type: "index", Name: "review_attempt_memberships_open", Table: "review_attempt_memberships", SQL: `CREATE UNIQUE INDEX review_attempt_memberships_open ON review_attempt_memberships(project_id,source,source_attempt_id) WHERE end_revision IS NULL`},
	{Type: "index", Name: "review_attempt_memberships_page", Table: "review_attempt_memberships", SQL: `CREATE INDEX review_attempt_memberships_page ON review_attempt_memberships(project_id,pull_number,position DESC,start_revision DESC)`},
	{Type: "index", Name: "review_current_attempt_order_latest", Table: "review_current_attempt_order", SQL: `CREATE INDEX review_current_attempt_order_latest ON review_current_attempt_order(project_id,pull_number,channel,sort_key DESC,position DESC)`},
	{Type: "index", Name: "review_current_run_order_eligible", Table: "review_current_run_order", SQL: `CREATE INDEX review_current_run_order_eligible ON review_current_run_order(project_id,pull_number,channel,run_order DESC) WHERE outcome='completed' AND finalized=1`},
	{Type: "index", Name: "review_pull_memberships_open", Table: "review_pull_memberships", SQL: `CREATE UNIQUE INDEX review_pull_memberships_open ON review_pull_memberships(project_id,number) WHERE end_revision IS NULL`},
	{Type: "index", Name: "review_pull_memberships_page", Table: "review_pull_memberships", SQL: `CREATE INDEX review_pull_memberships_page ON review_pull_memberships(project_id,position,start_revision DESC)`},
	{Type: "index", Name: "review_retired_memberships_open", Table: "review_retired_memberships", SQL: `CREATE UNIQUE INDEX review_retired_memberships_open ON review_retired_memberships(project_id,number) WHERE end_revision IS NULL`},
	{Type: "index", Name: "review_retired_memberships_page", Table: "review_retired_memberships", SQL: `CREATE INDEX review_retired_memberships_page ON review_retired_memberships(project_id,position,start_revision DESC)`},
	{Type: "index", Name: "review_run_memberships_open", Table: "review_run_memberships", SQL: `CREATE UNIQUE INDEX review_run_memberships_open ON review_run_memberships(project_id,id) WHERE end_revision IS NULL`},
	{Type: "index", Name: "review_run_memberships_page", Table: "review_run_memberships", SQL: `CREATE INDEX review_run_memberships_page ON review_run_memberships(project_id,pull_number,run_order DESC,start_revision DESC)`},
	{Type: "index", Name: "review_run_versions_external_source", Table: "review_run_versions", SQL: `CREATE INDEX review_run_versions_external_source ON review_run_versions(project_id,source_run_id)`},
	{Type: "index", Name: "review_run_versions_source_revision", Table: "review_run_versions", SQL: `CREATE INDEX review_run_versions_source_revision ON review_run_versions(project_id,source,source_run_id,finalized,version_revision DESC)`},
	{Type: "index", Name: "review_size_completions_ended", Table: "review_size_completions", SQL: `CREATE INDEX review_size_completions_ended ON review_size_completions(project_id,end_revision,pull_number,start_revision) WHERE end_revision IS NOT NULL`},
	{Type: "index", Name: "review_size_completions_open", Table: "review_size_completions", SQL: `CREATE UNIQUE INDEX review_size_completions_open ON review_size_completions(project_id,pull_number) WHERE end_revision IS NULL`},
	{Type: "index", Name: "review_topology_claims_ended", Table: "review_topology_claims", SQL: `CREATE INDEX review_topology_claims_ended ON review_topology_claims(project_id,end_revision,kind,repository_id,ref,start_revision) WHERE end_revision IS NOT NULL`},
	{Type: "index", Name: "review_topology_claims_open", Table: "review_topology_claims", SQL: `CREATE UNIQUE INDEX review_topology_claims_open ON review_topology_claims(project_id,kind,repository_id,ref) WHERE end_revision IS NULL`},
	{Type: "view", Name: "review_attempts", Table: "review_attempts", SQL: `CREATE VIEW review_attempts AS SELECT s.project_id AS project_id,s.snapshot_id AS snapshot_id,c.pull_number AS pull_number,c.position AS position,c.source AS source,c.source_attempt_id AS source_attempt_id,v.channel AS channel,v.head_sha AS head_sha,v.state AS state,v.started_at AS started_at,v.finished_at AS finished_at,v.duration_seconds AS duration_seconds,v.source_run_id AS source_run_id,v.trigger_id AS trigger_id,v.provider_review_id AS provider_review_id,v.reason AS reason FROM review_snapshots s CROSS JOIN review_workspace w ON w.project_id=s.project_id AND w.snapshot_id=s.snapshot_id CROSS JOIN review_current_attempts c ON c.project_id=s.project_id CROSS JOIN review_attempt_memberships m ON c.project_id=m.project_id AND c.source=m.source AND c.source_attempt_id=m.source_attempt_id AND c.start_revision=m.start_revision AND c.pull_number=m.pull_number AND c.position=m.position CROSS JOIN review_attempt_versions v ON m.project_id=v.project_id AND m.source=v.source AND m.source_attempt_id=v.source_attempt_id AND m.version_revision=v.version_revision AND m.pull_number=v.pull_number UNION ALL SELECT s.project_id AS project_id,s.snapshot_id AS snapshot_id,m.pull_number AS pull_number,m.position AS position,m.source AS source,m.source_attempt_id AS source_attempt_id,v.channel AS channel,v.head_sha AS head_sha,v.state AS state,v.started_at AS started_at,v.finished_at AS finished_at,v.duration_seconds AS duration_seconds,v.source_run_id AS source_run_id,v.trigger_id AS trigger_id,v.provider_review_id AS provider_review_id,v.reason AS reason FROM review_snapshots s CROSS JOIN review_attempt_memberships m ON m.project_id=s.project_id AND m.start_revision<=s.revision AND (m.end_revision IS NULL OR s.revision<m.end_revision) CROSS JOIN review_attempt_versions v ON m.project_id=v.project_id AND m.source=v.source AND m.source_attempt_id=v.source_attempt_id AND m.version_revision=v.version_revision AND m.pull_number=v.pull_number WHERE NOT EXISTS(SELECT 1 FROM review_workspace w WHERE w.project_id=s.project_id AND w.snapshot_id=s.snapshot_id)`},
	{Type: "view", Name: "review_findings", Table: "review_findings", SQL: `CREATE VIEW review_findings AS SELECT r.project_id,r.snapshot_id,r.pull_number,r.id AS run_id,f.position,f.source_finding_id,t.title,t.detail,t.severity,f.disposition,f.decision_reason,f.actor,f.decided_at,f.fix_sha,f.proof_note,f.resolved_at,f.route_json,f.operational_proof_json FROM review_runs r JOIN review_finding_versions f ON f.project_id=r.project_id AND f.run_id=r.id AND f.run_version_revision=r.version_revision AND f.pull_number=r.pull_number JOIN review_finding_texts t ON t.project_id=f.project_id AND t.run_id=f.run_id AND t.source_finding_id=f.source_finding_id AND t.text_revision=f.text_revision`},
	{Type: "view", Name: "review_pulls", Table: "review_pulls", SQL: `CREATE VIEW review_pulls AS SELECT s.project_id AS project_id,s.snapshot_id AS snapshot_id,c.position AS position,c.number AS number,v.title AS title,v.state AS state,v.head_sha AS head_sha,v.base_ref AS base_ref,v.base_sha AS base_sha,v.ci_state AS ci_state,v.mergeability AS mergeability,v.complete AS complete,v.run_count AS run_count,v.attempt_count AS attempt_count,v.recent_runs_json AS recent_runs_json,v.latest_attempts_json AS latest_attempts_json,v.metadata_json AS metadata_json,` + deliverySelectedInView + ` AS delivery_selected FROM review_snapshots s CROSS JOIN review_workspace w ON w.project_id=s.project_id AND w.snapshot_id=s.snapshot_id CROSS JOIN review_current_pulls c ON c.project_id=s.project_id CROSS JOIN review_pull_memberships m ON c.project_id=m.project_id AND c.number=m.number AND c.start_revision=m.start_revision AND c.position=m.position CROSS JOIN review_pull_versions v ON m.project_id=v.project_id AND m.number=v.number AND m.version_revision=v.version_revision UNION ALL SELECT s.project_id AS project_id,s.snapshot_id AS snapshot_id,m.position AS position,m.number AS number,v.title AS title,v.state AS state,v.head_sha AS head_sha,v.base_ref AS base_ref,v.base_sha AS base_sha,v.ci_state AS ci_state,v.mergeability AS mergeability,v.complete AS complete,v.run_count AS run_count,v.attempt_count AS attempt_count,v.recent_runs_json AS recent_runs_json,v.latest_attempts_json AS latest_attempts_json,v.metadata_json AS metadata_json,` + deliverySelectedInView + ` AS delivery_selected FROM review_snapshots s CROSS JOIN review_pull_memberships m ON m.project_id=s.project_id AND m.start_revision<=s.revision AND (m.end_revision IS NULL OR s.revision<m.end_revision) CROSS JOIN review_pull_versions v ON m.project_id=v.project_id AND m.number=v.number AND m.version_revision=v.version_revision WHERE NOT EXISTS(SELECT 1 FROM review_workspace w WHERE w.project_id=s.project_id AND w.snapshot_id=s.snapshot_id)`},
	{Type: "view", Name: "review_retired_pulls", Table: "review_retired_pulls", SQL: `CREATE VIEW review_retired_pulls AS SELECT s.project_id AS project_id,s.snapshot_id AS snapshot_id,c.position AS position,c.number AS number,v.reason AS reason FROM review_snapshots s CROSS JOIN review_workspace w ON w.project_id=s.project_id AND w.snapshot_id=s.snapshot_id CROSS JOIN review_current_retired c ON c.project_id=s.project_id CROSS JOIN review_retired_memberships m ON c.project_id=m.project_id AND c.number=m.number AND c.start_revision=m.start_revision AND c.position=m.position CROSS JOIN review_retired_versions v ON m.project_id=v.project_id AND m.number=v.number AND m.version_revision=v.version_revision UNION ALL SELECT s.project_id AS project_id,s.snapshot_id AS snapshot_id,m.position AS position,m.number AS number,v.reason AS reason FROM review_snapshots s CROSS JOIN review_retired_memberships m ON m.project_id=s.project_id AND m.start_revision<=s.revision AND (m.end_revision IS NULL OR s.revision<m.end_revision) CROSS JOIN review_retired_versions v ON m.project_id=v.project_id AND m.number=v.number AND m.version_revision=v.version_revision WHERE NOT EXISTS(SELECT 1 FROM review_workspace w WHERE w.project_id=s.project_id AND w.snapshot_id=s.snapshot_id)`},
	{Type: "view", Name: "review_runs", Table: "review_runs", SQL: `CREATE VIEW review_runs AS SELECT s.project_id AS project_id,s.snapshot_id AS snapshot_id,c.pull_number AS pull_number,c.run_order AS run_order,c.id AS id,v.source AS source,v.source_run_id AS source_run_id,v.channel AS channel,v.head_sha AS head_sha,v.reviewer AS reviewer,v.scope AS scope,v.outcome AS outcome,v.attributable AS attributable,v.complete AS complete,v.started_at AS started_at,v.finished_at AS finished_at,v.found AS found,v.accepted AS accepted,v.routed AS routed,v.finalized AS finalized,v.fixed AS fixed,v.coverage_limits_json AS coverage_limits_json,s.revision AS snapshot_revision,v.version_revision AS version_revision FROM review_snapshots s CROSS JOIN review_workspace w ON w.project_id=s.project_id AND w.snapshot_id=s.snapshot_id CROSS JOIN review_current_runs c ON c.project_id=s.project_id CROSS JOIN review_run_memberships m ON c.project_id=m.project_id AND c.id=m.id AND c.start_revision=m.start_revision AND c.pull_number=m.pull_number AND c.run_order=m.run_order CROSS JOIN review_run_versions v ON m.project_id=v.project_id AND m.id=v.id AND m.version_revision=v.version_revision AND m.pull_number=v.pull_number UNION ALL SELECT s.project_id AS project_id,s.snapshot_id AS snapshot_id,m.pull_number AS pull_number,m.run_order AS run_order,m.id AS id,v.source AS source,v.source_run_id AS source_run_id,v.channel AS channel,v.head_sha AS head_sha,v.reviewer AS reviewer,v.scope AS scope,v.outcome AS outcome,v.attributable AS attributable,v.complete AS complete,v.started_at AS started_at,v.finished_at AS finished_at,v.found AS found,v.accepted AS accepted,v.routed AS routed,v.finalized AS finalized,v.fixed AS fixed,v.coverage_limits_json AS coverage_limits_json,s.revision AS snapshot_revision,v.version_revision AS version_revision FROM review_snapshots s CROSS JOIN review_run_memberships m ON m.project_id=s.project_id AND m.start_revision<=s.revision AND (m.end_revision IS NULL OR s.revision<m.end_revision) CROSS JOIN review_run_versions v ON m.project_id=v.project_id AND m.id=v.id AND m.version_revision=v.version_revision AND m.pull_number=v.pull_number WHERE NOT EXISTS(SELECT 1 FROM review_workspace w WHERE w.project_id=s.project_id AND w.snapshot_id=s.snapshot_id)`},
	{Type: "view", Name: "review_queue_pulls", Table: "review_queue_pulls", SQL: QueuePullsViewSQL},
}

func sameDDL(stored, expected string) bool { return stored == expected }

func activityCurrentSchema() []core.SchemaObject {
	ddl := ActivityIndexSchemaSQL()
	return []core.SchemaObject{
		{Type: "table", Name: "review_activity_current", Table: "review_activity_current", SQL: ddl[0]},
		{Type: "index", Name: "review_activity_project_time", Table: "review_activity_current", SQL: ddl[1]},
		{Type: "index", Name: "review_activity_pull_time", Table: "review_activity_current", SQL: ddl[2]},
		{Type: "table", Name: "review_activity_undated", Table: "review_activity_undated", SQL: ddl[3]},
	}
}

func runOrderCurrentSchema() []core.SchemaObject {
	ddl := RunOrderBasisSchemaSQL()
	return []core.SchemaObject{
		{Type: "table", Name: "review_run_order_bases", Table: "review_run_order_bases", SQL: ddl[0]},
		{Type: "table", Name: "review_run_order_transitions", Table: "review_run_order_transitions", SQL: ddl[1]},
		{Type: "table", Name: "review_worker_run_front", Table: "review_worker_run_front", SQL: ddl[2]},
		{Type: "index", Name: "review_worker_run_chronological", Table: "review_worker_run_front", SQL: ddl[3]},
		{Type: "table", Name: "review_delivery_child_candidates", Table: "review_delivery_child_candidates", SQL: ddl[4]},
		{Type: "index", Name: "review_delivery_child_candidates_pull", Table: "review_delivery_child_candidates", SQL: ddl[5]},
		{Type: "table", Name: "review_worker_run_totals", Table: "review_worker_run_totals", SQL: ddl[6]},
	}
}
