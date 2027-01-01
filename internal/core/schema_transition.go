package core

import (
	"context"
	"database/sql"

	"maps"
	"strings"
)

// main's code is moving to the schema in baselineSchema one part at a time.
// Until a part has moved, the two lists below keep what its code still needs.
// Delete an entry with the last code that reads it. This file goes with them.

// replacedSchema holds baseline objects that main's code needs in its own form,
// by the name they are created under.
var replacedSchema = map[string]string{
	"review_active_queue_snapshots": `CREATE TABLE review_active_queue_snapshots (
 project_id TEXT NOT NULL,
 snapshot_id TEXT NOT NULL,
 version_id TEXT NOT NULL, snapshot_revision INTEGER NOT NULL DEFAULT 0 CHECK(snapshot_revision>=0),
 PRIMARY KEY(project_id,snapshot_id),
 FOREIGN KEY(project_id,snapshot_id) REFERENCES review_snapshots(project_id,snapshot_id) ON DELETE CASCADE,
 FOREIGN KEY(project_id,version_id) REFERENCES review_active_queue_versions(project_id,id)
) WITHOUT ROWID`,
	"connector_event_subscriptions": `CREATE TABLE connector_event_subscriptions(
 id TEXT PRIMARY KEY,
 creation_id TEXT NOT NULL UNIQUE CHECK (creation_id <> ''),
 credential_id TEXT NOT NULL REFERENCES credentials(id),
 project_id TEXT NOT NULL,
 worker_id TEXT NOT NULL,
 event_name TEXT NOT NULL,
 arguments_json TEXT NOT NULL,
 callback_url TEXT NOT NULL,
 secret TEXT NOT NULL,
 previous_secret TEXT NOT NULL,
 rotated_at TEXT NOT NULL,
 expires_at TEXT NOT NULL,
 after_sequence INTEGER NOT NULL CHECK (after_sequence >= 0),
 created_at TEXT NOT NULL,
 updated_at TEXT NOT NULL,
 last_reminder_at TEXT NOT NULL DEFAULT '',
 delivery_revision INTEGER NOT NULL DEFAULT 1 CHECK (delivery_revision >= 1),
 pending_id TEXT NOT NULL DEFAULT '',
 pending_body TEXT NOT NULL DEFAULT '',
 pending_through INTEGER NOT NULL DEFAULT 0,
 pending_attempts INTEGER NOT NULL DEFAULT 0,
 pending_next_at TEXT NOT NULL DEFAULT '',
 CHECK ((pending_id='' AND pending_body='' AND pending_through=0 AND pending_attempts=0 AND pending_next_at='')
    OR (length(pending_id) BETWEEN 1 AND 256
      AND length(CAST(pending_body AS BLOB)) BETWEEN 1 AND 65536 AND json_valid(pending_body)
      AND pending_through > after_sequence AND pending_attempts BETWEEN 0 AND 5
      AND ((pending_attempts=0 AND pending_next_at='') OR (pending_attempts>0 AND pending_next_at<>'')))),
 FOREIGN KEY (project_id,worker_id) REFERENCES workers(project_id,id)
)`,
	"instance_health_issues":      `CREATE TABLE instance_health_issues (id TEXT PRIMARY KEY,kind TEXT NOT NULL CHECK(kind IN ('backup_local','backup_offsite','unclean_restart','stuck_review_operation','disk_low','memory_high','overload','restore_proof','wake_failed','wake_stuck','controller_fault','review_blocked','branch_ci_failed','job_blocked','job_quiet','worker_startup_missing','deploy_wait','coderabbit_chat_limit','computer_quiet','ci_read_failed','contact_missing','ci_read_passed')),subject TEXT NOT NULL CHECK(length(CAST(subject AS BLOB))<=160),severity TEXT NOT NULL CHECK(severity IN ('warning','critical')),state TEXT NOT NULL CHECK(state IN ('open','resolved')),first_seen_at TEXT NOT NULL,last_seen_at TEXT NOT NULL,occurrences INTEGER NOT NULL CHECK(occurrences>=1),detail TEXT NOT NULL CHECK(length(CAST(detail AS BLOB))<=400),resolved_at TEXT NOT NULL,resolution_note TEXT NOT NULL CHECK(length(CAST(resolution_note AS BLOB))<=400),notified_at TEXT NOT NULL,reminders INTEGER NOT NULL CHECK(reminders BETWEEN 0 AND 3),last_reminder_at TEXT NOT NULL,last_push_at TEXT NOT NULL,clear_pushed_at TEXT NOT NULL,project_id TEXT NOT NULL DEFAULT '',recipient TEXT NOT NULL DEFAULT '',escalated_at TEXT NOT NULL DEFAULT '',excluded_worker TEXT NOT NULL DEFAULT '', report_identity TEXT NOT NULL DEFAULT '' CHECK(report_identity='' OR (length(report_identity)=132 AND substr(report_identity,1,3)='h1:')),CHECK((state='open')=(resolved_at='')),CHECK((project_id='')=(recipient='')))`,
	"instance_health_issues_open": `CREATE UNIQUE INDEX instance_health_issues_open ON instance_health_issues(kind,CASE WHEN report_identity='' THEN subject ELSE report_identity END) WHERE state='open'`,
	"project_map_entries_editorial_order": `CREATE INDEX project_map_entries_editorial_order ON project_map_entries(project_id,archived,COALESCE(CASE WHEN json_valid(state_json) THEN
 CASE COALESCE(json_type(state_json,'$.position'),'null')
 WHEN 'null' THEN 0
 WHEN 'integer' THEN CASE WHEN json_extract(state_json,'$.position') BETWEEN 0 AND 1000000
 THEN json_extract(state_json,'$.position') END END END,-1),id)`,
	"review_retired_versions": `CREATE TABLE review_retired_versions (
 project_id TEXT NOT NULL,
 number INTEGER NOT NULL CHECK (number > 0 AND number <= 2147483647),
 version_revision INTEGER NOT NULL CHECK (version_revision >= 1),
 reason TEXT NOT NULL CHECK (reason IN ('superseded','defunct')),
 delivery_owned INTEGER NOT NULL CHECK (delivery_owned IN (0,1)),
 PRIMARY KEY (project_id,number,version_revision),
 FOREIGN KEY (project_id,version_revision) REFERENCES review_snapshots(project_id,revision) ON UPDATE NO ACTION ON DELETE NO ACTION
)`,
	"review_pulls": `CREATE VIEW review_pulls AS SELECT s.project_id AS project_id,s.snapshot_id AS snapshot_id,c.position AS position,c.number AS number,v.title AS title,v.state AS state,v.head_sha AS head_sha,v.base_ref AS base_ref,v.base_sha AS base_sha,v.ci_state AS ci_state,v.mergeability AS mergeability,v.complete AS complete,v.run_count AS run_count,v.attempt_count AS attempt_count,v.recent_runs_json AS recent_runs_json,v.latest_attempts_json AS latest_attempts_json,v.metadata_json AS metadata_json,EXISTS(
 SELECT 1 FROM review_queue_snapshots qs
 CROSS JOIN review_queue_versions qv ON (qv.project_id,qv.id)=(qs.project_id,qs.queue_version)
 CROSS JOIN json_each(qv.queue_json) member
 WHERE (qs.project_id,qs.snapshot_id)=(s.project_id,s.snapshot_id) AND member.value=m.number) AS delivery_selected FROM review_snapshots s CROSS JOIN review_workspace w ON w.project_id=s.project_id AND w.snapshot_id=s.snapshot_id CROSS JOIN review_current_pulls c ON c.project_id=s.project_id CROSS JOIN review_pull_memberships m ON c.project_id=m.project_id AND c.number=m.number AND c.start_revision=m.start_revision AND c.position=m.position CROSS JOIN review_pull_versions v ON m.project_id=v.project_id AND m.number=v.number AND m.version_revision=v.version_revision UNION ALL SELECT s.project_id AS project_id,s.snapshot_id AS snapshot_id,m.position AS position,m.number AS number,v.title AS title,v.state AS state,v.head_sha AS head_sha,v.base_ref AS base_ref,v.base_sha AS base_sha,v.ci_state AS ci_state,v.mergeability AS mergeability,v.complete AS complete,v.run_count AS run_count,v.attempt_count AS attempt_count,v.recent_runs_json AS recent_runs_json,v.latest_attempts_json AS latest_attempts_json,v.metadata_json AS metadata_json,EXISTS(
 SELECT 1 FROM review_queue_snapshots qs
 CROSS JOIN review_queue_versions qv ON (qv.project_id,qv.id)=(qs.project_id,qs.queue_version)
 CROSS JOIN json_each(qv.queue_json) member
 WHERE (qs.project_id,qs.snapshot_id)=(s.project_id,s.snapshot_id) AND member.value=m.number) AS delivery_selected FROM review_snapshots s CROSS JOIN review_pull_memberships m ON m.project_id=s.project_id AND m.start_revision<=s.revision AND (m.end_revision IS NULL OR s.revision<m.end_revision) CROSS JOIN review_pull_versions v ON m.project_id=v.project_id AND m.number=v.number AND m.version_revision=v.version_revision WHERE NOT EXISTS(SELECT 1 FROM review_workspace w WHERE w.project_id=s.project_id AND w.snapshot_id=s.snapshot_id)`,
	"review_queue_pulls":               `CREATE VIEW review_queue_pulls AS SELECT s.project_id AS project_id,s.snapshot_id AS snapshot_id,CASE WHEN s.revision<=CAST(legacy.value AS INTEGER) THEN c.position ELSE q.key END AS position,c.number AS number,v.title AS title,v.state AS state,v.head_sha AS head_sha,v.base_ref AS base_ref,v.base_sha AS base_sha,v.ci_state AS ci_state,v.mergeability AS mergeability,v.complete AS complete,v.run_count AS run_count,v.attempt_count AS attempt_count,v.recent_runs_json AS recent_runs_json,v.latest_attempts_json AS latest_attempts_json,v.metadata_json AS metadata_json FROM review_snapshots s CROSS JOIN review_workspace w ON w.project_id=s.project_id AND w.snapshot_id=s.snapshot_id CROSS JOIN review_queue_snapshots qs ON qs.project_id=s.project_id AND qs.snapshot_id=s.snapshot_id CROSS JOIN review_queue_versions qv ON qv.project_id=qs.project_id AND qv.id=qs.queue_version CROSS JOIN json_each(qv.queue_json) q LEFT JOIN metadata legacy ON legacy.key='review_queue_membership:legacy_positions:'||s.project_id CROSS JOIN review_current_pulls c ON c.project_id=s.project_id AND c.number=q.value CROSS JOIN review_pull_memberships m ON c.project_id=m.project_id AND c.number=m.number AND c.start_revision=m.start_revision AND c.position=m.position CROSS JOIN review_pull_versions v ON m.project_id=v.project_id AND m.number=v.number AND m.version_revision=v.version_revision UNION ALL SELECT s.project_id AS project_id,s.snapshot_id AS snapshot_id,CASE WHEN s.revision<=CAST(legacy.value AS INTEGER) THEN m.position ELSE q.key END AS position,m.number AS number,v.title AS title,v.state AS state,v.head_sha AS head_sha,v.base_ref AS base_ref,v.base_sha AS base_sha,v.ci_state AS ci_state,v.mergeability AS mergeability,v.complete AS complete,v.run_count AS run_count,v.attempt_count AS attempt_count,v.recent_runs_json AS recent_runs_json,v.latest_attempts_json AS latest_attempts_json,v.metadata_json AS metadata_json FROM review_snapshots s CROSS JOIN review_queue_snapshots qs ON qs.project_id=s.project_id AND qs.snapshot_id=s.snapshot_id CROSS JOIN review_queue_versions qv ON qv.project_id=qs.project_id AND qv.id=qs.queue_version CROSS JOIN json_each(qv.queue_json) q LEFT JOIN metadata legacy ON legacy.key='review_queue_membership:legacy_positions:'||s.project_id CROSS JOIN review_pull_memberships m ON m.project_id=s.project_id AND m.number=q.value AND m.start_revision<=s.revision AND (m.end_revision IS NULL OR s.revision<m.end_revision) CROSS JOIN review_pull_versions v ON m.project_id=v.project_id AND m.number=v.number AND m.version_revision=v.version_revision WHERE NOT EXISTS(SELECT 1 FROM review_workspace w WHERE w.project_id=s.project_id AND w.snapshot_id=s.snapshot_id)`,
	"inbox_sender_unacknowledged_page": `CREATE INDEX inbox_sender_unacknowledged_page ON inbox_messages(project_id,sender_worker_id,sequence) WHERE origin_kind='worker' AND outbox_state<3`,
	"review_source_retries_due":        `CREATE INDEX review_source_retries_due ON review_source_retries(julianday(retry_not_before))`,
}

// extraSchema holds objects the baseline no longer has, in creation order.
var extraSchema = []string{
	`CREATE INDEX workers_project_display_name ON workers(project_id,lower(name),id)`,
	`CREATE INDEX events_assignment_recipient_sequence ON events(project_id,json_extract(payload_json,'$.recipient_worker_id'),sequence) WHERE event_type IN ('job.assigned','job.unassigned')`,
	`CREATE INDEX events_assignment_recipient_expiry ON events(project_id,json_extract(payload_json,'$.recipient_worker_id'),julianday(created_at),sequence) WHERE event_type IN ('job.assigned','job.unassigned')`,
	`CREATE INDEX events_message_sent_resource ON events(project_id,resource_id) WHERE event_type='message.sent'`,
	`CREATE INDEX events_review_observed_snapshot ON events(project_id,resource_id,revision) WHERE event_type='review.observed'`,
	`CREATE INDEX events_job_ready_resource_sequence ON events(project_id,resource_id,sequence) WHERE event_type='job.ready'`,
	`CREATE TABLE worker_host_wake_approvals (
 project_id TEXT NOT NULL,
 worker_id TEXT NOT NULL,
 host TEXT NOT NULL CHECK(host=lower(host)),
 target TEXT NOT NULL,
 generation INTEGER NOT NULL CHECK(generation>=1),
 PRIMARY KEY(project_id,worker_id),
 UNIQUE(host,target),
 FOREIGN KEY(project_id,worker_id) REFERENCES worker_host_wake_claims(project_id,worker_id) ON DELETE CASCADE
)`,
	`CREATE TABLE job_assignment_cutover (
 singleton INTEGER PRIMARY KEY CHECK(singleton=1),
 legacy_through_sequence INTEGER NOT NULL CHECK(legacy_through_sequence>=0)
) STRICT`,
	`CREATE TABLE job_assignment_provenance (
 project_id TEXT NOT NULL,
 job_id TEXT NOT NULL,
 revision INTEGER NOT NULL CHECK(revision>=1),
 actor_principal_id TEXT NOT NULL CHECK(length(actor_principal_id)>0),
 actor_worker_id TEXT,
 previous_worker_id TEXT,
 next_worker_id TEXT,
 sender_omitted INTEGER NOT NULL DEFAULT 0 CHECK(sender_omitted IN (0,1) AND (sender_omitted=0 OR actor_worker_id IS NOT NULL)),
 PRIMARY KEY(project_id,job_id,revision),
 FOREIGN KEY(project_id,job_id) REFERENCES jobs(project_id,id),
 FOREIGN KEY(project_id,actor_worker_id) REFERENCES workers(project_id,id),
 FOREIGN KEY(project_id,previous_worker_id) REFERENCES workers(project_id,id),
 FOREIGN KEY(project_id,next_worker_id) REFERENCES workers(project_id,id),
 CHECK(previous_worker_id IS NOT next_worker_id),
 CHECK(revision>1 OR previous_worker_id IS NULL),
 CHECK((previous_worker_id IS NOT NULL AND previous_worker_id IS NOT actor_worker_id)
    OR (next_worker_id IS NOT NULL AND next_worker_id IS NOT actor_worker_id))
) STRICT`,
	`CREATE TRIGGER job_assignment_cutover_insert BEFORE INSERT ON job_assignment_cutover
 WHEN EXISTS(SELECT 1 FROM job_assignment_cutover)
 BEGIN SELECT RAISE(ABORT,'assignment cutover is immutable'); END`,
	`CREATE TRIGGER job_assignment_cutover_update BEFORE UPDATE ON job_assignment_cutover
 BEGIN SELECT RAISE(ABORT,'assignment cutover is immutable'); END`,
	`CREATE TRIGGER job_assignment_cutover_delete BEFORE DELETE ON job_assignment_cutover
 BEGIN SELECT RAISE(ABORT,'assignment cutover is immutable'); END`,
	`CREATE TRIGGER job_assignment_provenance_update BEFORE UPDATE ON job_assignment_provenance
 BEGIN SELECT RAISE(ABORT,'assignment attribution is immutable'); END`,
	`CREATE TRIGGER job_assignment_provenance_event AFTER INSERT ON events
 WHEN NEW.event_type IN ('job.assigned','job.unassigned') AND NOT EXISTS(
  SELECT 1 FROM job_assignment_cutover c
  JOIN job_assignment_provenance p ON p.project_id=NEW.project_id AND p.job_id=NEW.resource_id AND p.revision=NEW.revision
  JOIN jobs j ON j.project_id=p.project_id AND j.id=p.job_id AND j.revision=p.revision AND j.worker_id IS p.next_worker_id
  JOIN job_history h ON h.project_id=p.project_id AND h.job_id=p.job_id AND h.revision=p.revision AND h.actor_id=p.actor_principal_id
  WHERE c.singleton=1 AND NEW.sequence>c.legacy_through_sequence AND p.actor_principal_id=NEW.actor_id
  AND CASE WHEN json_valid(NEW.payload_json) THEN
   json_type(NEW.payload_json)='object'
   AND json_type(NEW.payload_json,'$.recipient_worker_id')='text'
   AND json_extract(NEW.payload_json,'$.recipient_worker_id')=CASE NEW.event_type
    WHEN 'job.assigned' THEN p.next_worker_id ELSE p.previous_worker_id END
   AND json_extract(NEW.payload_json,'$.recipient_worker_id') IS NOT p.actor_worker_id
   AND (SELECT count(*) FROM json_each(NEW.payload_json))=CASE WHEN p.actor_worker_id IS NULL OR p.sender_omitted=1 THEN 1 ELSE 2 END
   AND CASE WHEN p.actor_worker_id IS NULL OR p.sender_omitted=1 THEN json_type(NEW.payload_json,'$.sender_worker_id') IS NULL
    ELSE json_type(NEW.payload_json,'$.sender_worker_id')='text'
     AND json_extract(NEW.payload_json,'$.sender_worker_id')=p.actor_worker_id END
  ELSE 0 END
 )
 BEGIN SELECT RAISE(ABORT,'assignment event has no exact attributed transition'); END`,
	`CREATE TABLE project_map_import_first_captures (
 project_id TEXT NOT NULL,
 source_key TEXT NOT NULL,
 item_key TEXT NOT NULL,
 entry_revision INTEGER NOT NULL CHECK(entry_revision>=2),
 entry_id TEXT NOT NULL,
 source_revision INTEGER NOT NULL CHECK(source_revision>=2),
 PRIMARY KEY(project_id,source_key,item_key,entry_revision),
 FOREIGN KEY(project_id,source_key,source_revision) REFERENCES project_map_import_history(project_id,source_key,revision) ON DELETE CASCADE,
 FOREIGN KEY(project_id,entry_id,entry_revision) REFERENCES project_map_entry_history(project_id,entry_id,revision)
 )`,
	`CREATE TABLE project_map_import_initial_captures (
 project_id TEXT NOT NULL,
 source_key TEXT NOT NULL,
 item_key TEXT NOT NULL,
 entry_id TEXT NOT NULL,
 entry_revision INTEGER NOT NULL CHECK(entry_revision=1),
 source_revision INTEGER NOT NULL CHECK(source_revision>=1),
 PRIMARY KEY(project_id,source_key,item_key),
 FOREIGN KEY(project_id,source_key,source_revision) REFERENCES project_map_import_history(project_id,source_key,revision) ON DELETE CASCADE,
 FOREIGN KEY(project_id,entry_id,entry_revision) REFERENCES project_map_entry_history(project_id,entry_id,revision)
 )`,
	`CREATE TABLE project_map_import_latest_occurrences (
 project_id TEXT NOT NULL,
 source_key TEXT NOT NULL,
 item_key TEXT NOT NULL,
 source_revision INTEGER NOT NULL CHECK(typeof(source_revision)='integer' AND source_revision>=1),
 PRIMARY KEY(project_id,source_key,item_key),
 FOREIGN KEY(project_id,source_key,source_revision) REFERENCES project_map_import_history(project_id,source_key,revision) ON DELETE CASCADE
 )`,
	`CREATE TABLE project_map_import_source_proofs (
 project_id TEXT NOT NULL,
 source_key TEXT NOT NULL,
 revision INTEGER NOT NULL CHECK(revision>=1),
 record_sha256 TEXT NOT NULL CHECK(length(record_sha256)=64),
 PRIMARY KEY(project_id,source_key,revision),
 FOREIGN KEY(project_id,source_key,revision) REFERENCES project_map_import_history(project_id,source_key,revision) ON DELETE CASCADE
 )`,
	`CREATE INDEX project_map_approval_entry_revision ON project_map_import_approval_history(project_id,source_key,item_key,entry_revision,source_revision)`,
	`CREATE INDEX project_map_approval_source_revision ON project_map_import_approval_history(project_id,source_key,source_revision)`,
	`CREATE INDEX project_map_first_capture_source_revision ON project_map_import_first_captures(project_id,source_key,source_revision)`,
	`CREATE INDEX project_map_import_item_source_revision ON project_map_import_items(project_id,source_key,source_revision)`,
	`CREATE INDEX project_map_import_latest_occurrence_source_revision ON project_map_import_latest_occurrences(project_id,source_key,source_revision)`,
	`CREATE INDEX project_map_import_membership_source_revision ON project_map_import_membership(project_id,source_key,source_revision)`,
	`CREATE INDEX project_map_initial_capture_source_revision
 ON project_map_import_initial_captures(project_id,source_key,source_revision)`,
	`CREATE INDEX project_map_latest_approval_source_revision ON project_map_import_approvals(project_id,source_key,source_revision)`,
	`CREATE TABLE active_worker_display (
 project_id TEXT NOT NULL,id TEXT NOT NULL,name TEXT NOT NULL,
 PRIMARY KEY(project_id,id),
 FOREIGN KEY(project_id,id) REFERENCES workers(project_id,id) ON DELETE CASCADE
)`,
	`CREATE INDEX active_worker_display_order ON active_worker_display(project_id,lower(name),id)`,
	`CREATE TRIGGER active_worker_display_create AFTER INSERT ON workers
 WHEN NOT EXISTS(SELECT 1 FROM worker_retirements WHERE project_id=NEW.project_id AND worker_id=NEW.id)
 BEGIN INSERT INTO active_worker_display(project_id,id,name) VALUES(NEW.project_id,NEW.id,NEW.name); END`,
	`CREATE TRIGGER active_worker_display_rename AFTER UPDATE OF name ON workers
 BEGIN UPDATE active_worker_display SET name=NEW.name WHERE project_id=OLD.project_id AND id=OLD.id; END`,
	`CREATE TRIGGER active_worker_display_retire AFTER INSERT ON worker_retirements
 BEGIN DELETE FROM active_worker_display WHERE project_id=NEW.project_id AND id=NEW.worker_id; END`,
	`CREATE TRIGGER active_worker_display_unretire AFTER DELETE ON worker_retirements
 BEGIN INSERT INTO active_worker_display(project_id,id,name)
  SELECT project_id,id,name FROM workers WHERE project_id=OLD.project_id AND id=OLD.worker_id; END`,
	`CREATE TABLE inbox_worker_creation (
 message_sequence INTEGER PRIMARY KEY REFERENCES inbox_messages(sequence),
 sent_sequence INTEGER NOT NULL CHECK(typeof(sent_sequence)='integer' AND sent_sequence>=0)
)`,
	`CREATE INDEX inbox_recipient_unread_page ON inbox_messages(project_id,recipient_worker_id,sequence) WHERE outbox_state<2`,
	`CREATE INDEX inbox_recipient_pending_page ON inbox_messages(project_id,recipient_worker_id,sequence) WHERE outbox_state<3`,
	`CREATE INDEX inbox_recipient_worker_unread_page ON inbox_messages(project_id,recipient_worker_id,sequence) WHERE outbox_state<2 AND origin_kind='worker'`,
	`CREATE INDEX inbox_recipient_worker_pending_page ON inbox_messages(project_id,recipient_worker_id,sequence) WHERE outbox_state<3 AND origin_kind='worker'`,
	`CREATE TABLE inbox_contact_notices (
 project_id TEXT NOT NULL,
 message_id TEXT NOT NULL,
 kind TEXT NOT NULL CHECK(kind IN ('branch_red','queued_merge')),
 branch TEXT NOT NULL CHECK(length(CAST(branch AS BLOB)) BETWEEN 1 AND 200),
 pull_number INTEGER NOT NULL CHECK(pull_number BETWEEN 0 AND 2147483647),
 checks TEXT NOT NULL CHECK(length(CAST(checks AS BLOB))<=420),
 quiet INTEGER NOT NULL CHECK(quiet IN (0,1)),
 inactive INTEGER NOT NULL DEFAULT 0 CHECK(inactive IN (0,1)),
 PRIMARY KEY(project_id,message_id),
 FOREIGN KEY(project_id,message_id) REFERENCES inbox_messages(project_id,id) ON DELETE CASCADE,
 CHECK((kind='branch_red' AND pull_number=0) OR (kind='queued_merge' AND pull_number>0 AND checks='' AND inactive=0))
 )`,
	`CREATE INDEX inbox_contact_active_branch ON inbox_contact_notices(project_id,branch) WHERE kind='branch_red' AND inactive=0`,
	`CREATE INDEX inbox_wake_pending ON inbox_messages(project_id,recipient_worker_id,sequence) WHERE outbox_state IN (1,2)`,
	`CREATE TABLE review_size_completions (
 project_id TEXT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
 pull_number INTEGER NOT NULL CHECK(typeof(pull_number)='integer' AND pull_number BETWEEN 1 AND 2147483647),
 start_revision INTEGER NOT NULL CHECK(typeof(start_revision)='integer' AND start_revision>=1),
 end_revision INTEGER CHECK(end_revision IS NULL OR (typeof(end_revision)='integer' AND end_revision>start_revision)),
 completed_count INTEGER NOT NULL CHECK(typeof(completed_count)='integer' AND completed_count>=0),
 PRIMARY KEY(project_id,pull_number,start_revision)
)`,
	`CREATE TABLE review_topology_claims (
 project_id TEXT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
 kind TEXT NOT NULL CHECK(kind IN ('head','delivery','all_head')),
 repository_id INTEGER NOT NULL CHECK(typeof(repository_id)='integer' AND ((kind IN ('head','all_head') AND repository_id>0) OR (kind='delivery' AND repository_id=0))),
 ref TEXT NOT NULL CHECK(typeof(ref)='text' AND length(CAST(ref AS BLOB)) BETWEEN 1 AND 255),
 start_revision INTEGER NOT NULL CHECK(typeof(start_revision)='integer' AND start_revision>=1),
 end_revision INTEGER CHECK(end_revision IS NULL OR (typeof(end_revision)='integer' AND end_revision>start_revision)),
 claims INTEGER NOT NULL CHECK(typeof(claims)='integer' AND claims BETWEEN 1 AND 2147483647),
 sum_open_pull_numbers INTEGER NOT NULL CHECK(typeof(sum_open_pull_numbers)='integer' AND sum_open_pull_numbers BETWEEN 0 AND 2305843008139952128 AND sum_open_pull_numbers<=claims*2147483647 AND (kind='head' OR (kind='all_head' AND sum_open_pull_numbers>=claims) OR (kind='delivery' AND sum_open_pull_numbers=0))),
 PRIMARY KEY(project_id,kind,repository_id,ref,start_revision)
)`,
	`CREATE INDEX review_size_completions_ended ON review_size_completions(project_id,end_revision,pull_number,start_revision) WHERE end_revision IS NOT NULL`,
	`CREATE UNIQUE INDEX review_size_completions_open ON review_size_completions(project_id,pull_number) WHERE end_revision IS NULL`,
	`CREATE INDEX review_topology_claims_ended ON review_topology_claims(project_id,end_revision,kind,repository_id,ref,start_revision) WHERE end_revision IS NOT NULL`,
	`CREATE UNIQUE INDEX review_topology_claims_open ON review_topology_claims(project_id,kind,repository_id,ref) WHERE end_revision IS NULL`,
	`CREATE TABLE review_run_order_bases (
 project_id TEXT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
 pull_number INTEGER NOT NULL CHECK(pull_number BETWEEN 1 AND 2147483647),
 effective_revision INTEGER NOT NULL CHECK(effective_revision>0),
 prefix_end_order INTEGER NOT NULL CHECK(prefix_end_order>=-1),
 PRIMARY KEY(project_id,pull_number,effective_revision)
 )`,
	`CREATE TABLE review_run_order_transitions (
 project_id TEXT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
 pull_number INTEGER NOT NULL CHECK(pull_number BETWEEN 1 AND 2147483647),
 effective_revision INTEGER NOT NULL CHECK(effective_revision>0),
 prefix_end_order INTEGER NOT NULL CHECK(prefix_end_order>=-1),
 PRIMARY KEY(project_id,pull_number,effective_revision)
 )`,
	`CREATE TABLE review_worker_run_front (
 project_id TEXT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
 id TEXT NOT NULL,
 pull_number INTEGER NOT NULL CHECK(pull_number BETWEEN 1 AND 2147483647),
 start_revision INTEGER NOT NULL CHECK(start_revision>0),
 physical_order INTEGER NOT NULL CHECK(physical_order>=0),
 event_known INTEGER NOT NULL CHECK(event_known IN (0,1)),
 event_seconds INTEGER NOT NULL,
 event_nanos INTEGER NOT NULL CHECK(event_nanos BETWEEN 0 AND 999999999),
 PRIMARY KEY(project_id,id),
 CHECK(event_known=1 OR (event_seconds=0 AND event_nanos=0))
 )`,
	`CREATE INDEX review_worker_run_chronological ON review_worker_run_front(
 project_id,pull_number,event_known DESC,event_seconds DESC,event_nanos DESC,physical_order DESC,id DESC
 )`,
	`CREATE TABLE review_delivery_child_candidates (
 project_id TEXT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
 id TEXT NOT NULL,
 pull_number INTEGER NOT NULL CHECK(pull_number BETWEEN 1 AND 2147483647),
 PRIMARY KEY(project_id,id)
 )`,
	`CREATE INDEX review_delivery_child_candidates_pull ON review_delivery_child_candidates(project_id,pull_number,id)`,
	`CREATE TABLE review_worker_run_totals (
 project_id TEXT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
 pull_number INTEGER NOT NULL CHECK(pull_number BETWEEN 1 AND 2147483647),
 count INTEGER NOT NULL CHECK(typeof(count)='integer' AND count>0),
 PRIMARY KEY(project_id,pull_number)
 )`,
	`CREATE TABLE review_nonworker_front_pulls (
 project_id TEXT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
 pull_number INTEGER NOT NULL CHECK(pull_number BETWEEN 1 AND 2147483647),
 indexed INTEGER NOT NULL CHECK(indexed IN (0,1)),
 PRIMARY KEY(project_id,pull_number)
 )`,
	`CREATE TABLE review_nonworker_run_front (
 project_id TEXT NOT NULL,
 pull_number INTEGER NOT NULL,
 id TEXT NOT NULL,
 start_revision INTEGER NOT NULL CHECK(start_revision>0),
 physical_order INTEGER NOT NULL CHECK(physical_order>=0),
 event_known INTEGER NOT NULL CHECK(event_known IN (0,1)),
 event_seconds INTEGER NOT NULL,
 event_nanos INTEGER NOT NULL CHECK(event_nanos BETWEEN 0 AND 999999999),
 PRIMARY KEY(project_id,id),
 FOREIGN KEY(project_id,pull_number) REFERENCES review_nonworker_front_pulls(project_id,pull_number) ON DELETE CASCADE,
 CHECK(event_known=1 OR (event_seconds=0 AND event_nanos=0))
 )`,
	`CREATE INDEX review_nonworker_run_chronological ON review_nonworker_run_front(
 project_id,pull_number,event_known DESC,event_seconds DESC,event_nanos DESC,physical_order DESC,id DESC
 )`,
	`CREATE TRIGGER review_pull_versions_window_update AFTER UPDATE OF project_id,number,version_revision,state,head_sha,base_ref,base_sha,metadata_json ON review_pull_versions BEGIN INSERT INTO metadata(key,value) VALUES('review:queue_window_epoch',lower(hex(randomblob(16))))
 ON CONFLICT(key) DO UPDATE SET value=excluded.value; END`,
	`CREATE TRIGGER review_pull_versions_window_delete AFTER DELETE ON review_pull_versions BEGIN INSERT INTO metadata(key,value) VALUES('review:queue_window_epoch',lower(hex(randomblob(16))))
 ON CONFLICT(key) DO UPDATE SET value=excluded.value; END`,
	`CREATE TRIGGER review_retired_versions_window_update AFTER UPDATE OF project_id,number,version_revision ON review_retired_versions BEGIN INSERT INTO metadata(key,value) VALUES('review:queue_window_epoch',lower(hex(randomblob(16))))
 ON CONFLICT(key) DO UPDATE SET value=excluded.value; END`,
	`CREATE TRIGGER review_retired_versions_window_delete AFTER DELETE ON review_retired_versions BEGIN INSERT INTO metadata(key,value) VALUES('review:queue_window_epoch',lower(hex(randomblob(16))))
 ON CONFLICT(key) DO UPDATE SET value=excluded.value; END`,
	`CREATE TRIGGER review_pull_memberships_window_update AFTER UPDATE ON review_pull_memberships WHEN NEW.start_revision IS NOT OLD.start_revision OR NEW.version_revision IS NOT OLD.version_revision
 OR NEW.number IS NOT OLD.number OR NEW.project_id IS NOT OLD.project_id OR NEW.position IS NOT OLD.position
 OR OLD.end_revision IS NOT NULL OR NEW.end_revision IS NOT (
 SELECT revision+1 FROM review_workspace WHERE project_id=NEW.project_id) BEGIN INSERT INTO metadata(key,value) VALUES('review:queue_window_epoch',lower(hex(randomblob(16))))
 ON CONFLICT(key) DO UPDATE SET value=excluded.value; END`,
	`CREATE TRIGGER review_pull_memberships_window_delete AFTER DELETE ON review_pull_memberships BEGIN INSERT INTO metadata(key,value) VALUES('review:queue_window_epoch',lower(hex(randomblob(16))))
 ON CONFLICT(key) DO UPDATE SET value=excluded.value; END`,
	`CREATE TRIGGER review_pull_memberships_window_insert AFTER INSERT ON review_pull_memberships WHEN NEW.start_revision <= (SELECT revision FROM review_workspace WHERE project_id=NEW.project_id) BEGIN INSERT INTO metadata(key,value) VALUES('review:queue_window_epoch',lower(hex(randomblob(16))))
 ON CONFLICT(key) DO UPDATE SET value=excluded.value; END`,
	`CREATE TRIGGER review_retired_memberships_window_update AFTER UPDATE ON review_retired_memberships WHEN NEW.start_revision IS NOT OLD.start_revision OR NEW.version_revision IS NOT OLD.version_revision
 OR NEW.number IS NOT OLD.number OR NEW.project_id IS NOT OLD.project_id OR NEW.position IS NOT OLD.position
 OR OLD.end_revision IS NOT NULL OR NEW.end_revision IS NOT (
 SELECT revision+1 FROM review_workspace WHERE project_id=NEW.project_id) BEGIN INSERT INTO metadata(key,value) VALUES('review:queue_window_epoch',lower(hex(randomblob(16))))
 ON CONFLICT(key) DO UPDATE SET value=excluded.value; END`,
	`CREATE TRIGGER review_retired_memberships_window_delete AFTER DELETE ON review_retired_memberships BEGIN INSERT INTO metadata(key,value) VALUES('review:queue_window_epoch',lower(hex(randomblob(16))))
 ON CONFLICT(key) DO UPDATE SET value=excluded.value; END`,
	`CREATE TRIGGER review_retired_memberships_window_insert AFTER INSERT ON review_retired_memberships WHEN NEW.start_revision <= (SELECT revision FROM review_workspace WHERE project_id=NEW.project_id) BEGIN INSERT INTO metadata(key,value) VALUES('review:queue_window_epoch',lower(hex(randomblob(16))))
 ON CONFLICT(key) DO UPDATE SET value=excluded.value; END`,
	`CREATE TABLE review_external_hosted_identities (
 project_id TEXT NOT NULL REFERENCES projects(id) ON DELETE CASCADE CHECK(typeof(project_id)='text' AND length(CAST(project_id AS BLOB)) BETWEEN 1 AND 1024),
 run_id TEXT NOT NULL CHECK(typeof(run_id)='text' AND length(run_id)=43),
 origin_snapshot_id TEXT NOT NULL CHECK(typeof(origin_snapshot_id)='text' AND length(origin_snapshot_id)=48),
 origin_revision INTEGER NOT NULL CHECK(typeof(origin_revision)='integer' AND origin_revision>0),
 origin_event_sequence INTEGER NOT NULL CHECK(typeof(origin_event_sequence)='integer' AND origin_event_sequence>0),
 repository_id INTEGER NOT NULL CHECK(typeof(repository_id)='integer' AND repository_id>0),
 pull_number INTEGER NOT NULL CHECK(typeof(pull_number)='integer' AND pull_number BETWEEN 1 AND 2147483647),
 source_run_id TEXT NOT NULL CHECK(typeof(source_run_id)='text' AND length(source_run_id) BETWEEN 40 AND 48),
 head_sha TEXT NOT NULL CHECK(typeof(head_sha)='text' AND length(head_sha)=40),
 provider_attempt_id TEXT NOT NULL CHECK(typeof(provider_attempt_id)='text' AND length(provider_attempt_id) IN (0,36)),
 review_ids_json TEXT NOT NULL CHECK(typeof(review_ids_json)='text' AND length(CAST(review_ids_json AS BLOB)) BETWEEN 2 AND 8192),
 PRIMARY KEY(project_id,run_id)
)`,
	`CREATE UNIQUE INDEX review_reservations_hosted_account_repository ON review_execution_reservations(provider,account,repository_id,action_class) WHERE action_class='hosted'`,
	`CREATE INDEX review_operations_draft_probe ON review_operations(id) WHERE state='queued' AND channel='cli' AND reason='cli_draft_wait'`,
	`CREATE INDEX review_observed_event_owner ON events(project_id,resource_id,revision) WHERE event_type='review.observed'`,
	`CREATE INDEX instance_health_report_quota ON instance_health_issues(kind,report_identity,state,first_seen_at) WHERE report_identity<>''`,
	`CREATE TABLE managed_backup_publication_holds(bundle_id TEXT PRIMARY KEY,destination TEXT NOT NULL,source_instance_id TEXT NOT NULL,manifest_sha256 TEXT NOT NULL,summary_json TEXT NOT NULL)`,
	`CREATE INDEX managed_backup_publication_destination ON managed_backup_publication_holds(destination,source_instance_id)`,
	`CREATE UNIQUE INDEX review_active_queue_snapshot_revision ON review_active_queue_snapshots(project_id,snapshot_revision)`,
	`CREATE TABLE review_active_queue_nodes (
 project_id TEXT NOT NULL REFERENCES projects(id),
 id BLOB NOT NULL CHECK(typeof(id)='blob' AND length(id)=32),
 left_id BLOB,
 right_id BLOB,
 contents BLOB NOT NULL CHECK(typeof(contents)='blob' AND length(contents) BETWEEN 81 AND 1105),
 PRIMARY KEY(project_id,id),
 FOREIGN KEY(project_id,left_id) REFERENCES review_active_queue_nodes(project_id,id),
 FOREIGN KEY(project_id,right_id) REFERENCES review_active_queue_nodes(project_id,id),
 CHECK(left_id IS NULL OR (typeof(left_id)='blob' AND length(left_id)=32)),
 CHECK(right_id IS NULL OR (typeof(right_id)='blob' AND length(right_id)=32))
) WITHOUT ROWID`,
	`CREATE INDEX review_active_queue_nodes_left ON review_active_queue_nodes(project_id,left_id) WHERE left_id IS NOT NULL`,
	`CREATE INDEX review_active_queue_nodes_right ON review_active_queue_nodes(project_id,right_id) WHERE right_id IS NOT NULL`,
	`CREATE TABLE review_active_queue_roots (
 project_id TEXT NOT NULL,
 version_id TEXT NOT NULL,
 root_id BLOB,
 PRIMARY KEY(project_id,version_id),
 FOREIGN KEY(project_id,version_id) REFERENCES review_active_queue_versions(project_id,id) ON DELETE CASCADE,
 FOREIGN KEY(project_id,root_id) REFERENCES review_active_queue_nodes(project_id,id),
 CHECK(root_id IS NULL OR (typeof(root_id)='blob' AND length(root_id)=32))
) WITHOUT ROWID`,
	`CREATE INDEX review_active_queue_roots_node ON review_active_queue_roots(project_id,root_id) WHERE root_id IS NOT NULL`,
	`CREATE TABLE review_active_queue_node_gc (
 project_id TEXT NOT NULL,
 node_id BLOB NOT NULL,
 PRIMARY KEY(project_id,node_id),
 FOREIGN KEY(project_id,node_id) REFERENCES review_active_queue_nodes(project_id,id)
) WITHOUT ROWID`,
	`CREATE TABLE job_typed_wait_audit_v1 (
	event_sequence INTEGER PRIMARY KEY REFERENCES events(sequence) ON DELETE CASCADE,
	reason BLOB NOT NULL CHECK(typeof(reason)='blob' AND length(reason) BETWEEN 1 AND 4096)
)`,
	`CREATE TABLE managed_backup_retention_scopes (source_instance_id TEXT NOT NULL,destination TEXT NOT NULL,pending INTEGER NOT NULL CHECK(pending IN (0,1)),PRIMARY KEY(source_instance_id,destination)) WITHOUT ROWID`,
}

// databaseSchema is every statement that creates a new database.
func databaseSchema() []string {
	out := make([]string, 0, len(baselineSchema)+len(extraSchema))
	for _, statement := range baselineSchema {
		if replacement, ok := replacedSchema[schemaObjectName(statement)]; ok {
			statement = replacement
		}
		out = append(out, statement)
	}
	return append(out, extraSchema...)
}

// schemaObjectName returns the name a CREATE statement gives its object.
func schemaObjectName(statement string) string {
	words := strings.Fields(strings.ReplaceAll(statement, "(", " ( "))
	for i, word := range words {
		switch word {
		case "TABLE", "INDEX", "VIEW", "TRIGGER":
			if i+4 < len(words) && words[i+1] == "IF" {
				i += 3
			}
			return strings.Trim(words[i+1], `"`)
		}
	}
	return ""
}

// transitionVersions holds the domain versions main's code still expects where
// they differ from the baseline's.
var transitionVersions = map[string]int{
	"coordination_import":               2,
	"event_assignment_expiry_index":     1,
	"event_assignment_index":            1,
	"event_job_ready_index":             1,
	"event_message_send_index":          1,
	"event_review_observed_index":       1,
	"inbox":                             9,
	"instance_health":                   7,
	"job_assignment_provenance":         1,
	"job_typed_wait_audit":              1,
	"managed_backup_retention":          1,
	"job_change_entries":                1,
	"jobs":                              14,
	"managed_backup_publications":       1,
	"oauth":                             1,
	"project_map":                       12,
	"project_presentation":              3,
	"project_roles":                     1,
	"project_tracking":                  1,
	"public_site":                       1,
	"review_active_queue_projection":    3,
	"review_current_nonworker_front":    1,
	"review_execution":                  12,
	"review_execution_indexes":          4,
	"review_external_hosted_identities": 1,
	"review_notifications":              1,
	"review_observed_event_index":       1,
	"review_policy":                     1,
	"review_queue_window_cache":         1,
	"review_route_policy":               2,
	"review_run_order_basis":            1,
	"review_scheduling":                 2,
	"reviews":                           18,
	"worker_display_order":              1,
	"worker_host_wake_approval":         1,
}

// domainVersions returns the version a new database records for each domain.
func domainVersions() map[string]int {
	versions := maps.Clone(baselineDomainVersions)
	maps.Copy(versions, transitionVersions)
	return versions
}

// extraRows are the boundaries main's code reads in an empty database: no event
// or message was written before it tracked who sent one.
var extraRows = []string{
	`INSERT INTO metadata(key,value) VALUES('inbox:native_worker_handling_through_sequence','0'),('inbox:worker_creation_through_message_sequence','0')`,
	`INSERT INTO job_assignment_cutover(singleton,legacy_through_sequence) VALUES(1,0)`,
}

const (
	eventAssignmentExpiryIndexName = "events_assignment_recipient_expiry"
	// EventAssignmentIndexName is the index assignment replay reads through.
	EventAssignmentIndexName = "events_assignment_recipient_sequence"
)

// The methods here let packages that still pass their own table definitions and
// layout checks start on the one-step database. databaseSchema already created
// the tables, and MatchesBaselineSchema checks all of them at once, so only the
// domain's version is checked. They go when those packages drop the leftovers.

// SchemaObject is one table, index or trigger a package still declares.
type SchemaObject struct{ Type, Name, Table, SQL string }

// EnsureSchemaVersion checks the domain's version; the rest is ignored.
func (s *Store) EnsureSchemaVersion(ctx context.Context, domain string, _ int, _ []string, _ func(context.Context, *sql.Conn) error) error {
	return s.EnsureSchema(ctx, domain)
}

// EnsureCurrentSchema checks the domain's version; the rest is ignored.
func (s *Store) EnsureCurrentSchema(ctx context.Context, domain string, _ int, _ []SchemaObject, _ func(string, string) bool, _ func(context.Context, *sql.Conn) error) error {
	return s.EnsureSchema(ctx, domain)
}

// EnsureCurrentSchemaWithInstall checks the domain's version; the rest is ignored.
func (s *Store) EnsureCurrentSchemaWithInstall(ctx context.Context, domain string, _ int, _ []SchemaObject, _ func(string, string) bool, _, _ func(context.Context, *sql.Conn) error) error {
	return s.EnsureSchema(ctx, domain)
}

// ValidateSchemaObjects accepts everything: the whole layout was compared already.
func ValidateSchemaObjects(context.Context, interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, string, []SchemaObject, func(string, string) bool) error {
	return nil
}

// OAuthSchemaInstalled is always true: every database has the sign-in tables.
func OAuthSchemaInstalled(context.Context, interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}) (bool, error) {
	return true, nil
}

// EventJobReadyIndexName names the index that finds a job's latest ready event.
const EventJobReadyIndexName = "events_job_ready_resource_sequence"

// PresentationWorkerDisplayNameIndexSQL is the index that sorts workers by name.
const PresentationWorkerDisplayNameIndexSQL = `CREATE INDEX workers_project_display_name ON workers(project_id,lower(name),id)`

// ValidateWorkerDisplayOrderIndex accepts everything: the whole layout was compared already.
func ValidateWorkerDisplayOrderIndex(context.Context, interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, bool) error {
	return nil
}
