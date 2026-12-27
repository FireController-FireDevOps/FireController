-- Offline only. See docs/releases.md. Keep the full v16 safety copy.
-- Refuse to discard correction history or leave v15 with unreadable route JSON.
BEGIN EXCLUSIVE;
CREATE TEMP TABLE downgrade_check(ok INTEGER NOT NULL CHECK(ok=1));
INSERT INTO downgrade_check VALUES (
 (SELECT value='16' FROM metadata WHERE key='schema:reviews')
 AND NOT EXISTS (SELECT 1 FROM review_finding_versions WHERE corrected_severity<>'' OR severity_reason<>'')
 AND NOT EXISTS (SELECT 1 FROM review_adjudication_changes WHERE instr(input_json,'"severity":')>0)
 AND NOT EXISTS (SELECT 1 FROM review_finding_route_revisions WHERE json_type(body_json,'$.severity') IS NOT NULL)
);
DROP TABLE downgrade_check;
DROP VIEW review_findings;
ALTER TABLE review_finding_versions DROP COLUMN severity_reason;
ALTER TABLE review_finding_versions DROP COLUMN corrected_severity;
CREATE VIEW review_findings AS SELECT r.project_id,r.snapshot_id,r.pull_number,r.id AS run_id,f.position,f.source_finding_id,t.title,t.detail,t.severity,f.disposition,f.decision_reason,f.actor,f.decided_at,f.fix_sha,f.proof_note,f.resolved_at,f.route_json,f.operational_proof_json FROM review_runs r JOIN review_finding_versions f ON f.project_id=r.project_id AND f.run_id=r.id AND f.run_version_revision=r.version_revision AND f.pull_number=r.pull_number JOIN review_finding_texts t ON t.project_id=f.project_id AND t.run_id=f.run_id AND t.source_finding_id=f.source_finding_id AND t.text_revision=f.text_revision;
UPDATE metadata SET value='15' WHERE key='schema:reviews';
COMMIT;
