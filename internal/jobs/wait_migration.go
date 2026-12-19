package jobs

import "github.com/FireController-FireDevOps/FireController/internal/core"

// The single upgrade from the live jobs domain converts open dependencies and
// text in place. Existing job history remains the same native archive.
var typedBlockerUpgrade = []string{
	core.JobTypedBlockersSQL,
	core.JobTypedBlockerTargetsSQL,
	core.JobWaitClockSQL,
	core.WorkerStartupSQL,
	core.WorkerStartupDueSQL,
	`INSERT INTO job_typed_blockers(project_id,job_id,id,kind,target_job)
	SELECT b.project_id,b.job_id,'blocker_'||lower(hex(randomblob(16))),'job',b.blocker_job_id FROM job_blockers b
	JOIN jobs prerequisite ON prerequisite.project_id=b.project_id AND prerequisite.id=b.blocker_job_id
	JOIN jobs dependent ON dependent.project_id=b.project_id AND dependent.id=b.job_id
	WHERE prerequisite.status<>'completed' AND dependent.status<>'completed'`,
	`INSERT INTO job_typed_blockers(project_id,job_id,id,kind,detail)
	SELECT p.project_id,p.job_id,'blocker_'||lower(hex(randomblob(16))),'text',p.blocker
	FROM job_progress p JOIN jobs j ON j.project_id=p.project_id AND j.id=p.job_id
	WHERE j.status<>'completed' AND trim(p.blocker,char(9,10,11,12,13,32,133,160,5760,8192,8193,8194,8195,8196,8197,8198,8199,8200,8201,8202,8232,8233,8239,8287,12288))<>''`,
	`INSERT INTO job_wait_clocks(project_id,job_id,quiet_since_unix)
	SELECT j.project_id,j.id,unixepoch(j.updated_at) FROM jobs j WHERE j.status='active'`,
	`UPDATE jobs SET revision=revision+1,
	status=CASE WHEN status='active' THEN 'blocked' ELSE status END,
	updated_at=strftime('%Y-%m-%dT%H:%M:%fZ','now')
	WHERE EXISTS(SELECT 1 FROM job_typed_blockers b WHERE b.project_id=jobs.project_id AND b.job_id=jobs.id)`,
	`UPDATE job_progress SET blocker='' WHERE blocker<>''`,
	`INSERT INTO job_history(project_id,job_id,revision,actor_id,state_json,created_at)
	SELECT j.project_id,j.id,j.revision,'service-job-schema',json_object(
	  'id',j.id,'project_id',j.project_id,'title',j.title,'brief',j.brief,'worker_id',COALESCE(j.worker_id,''),
	  'status',j.status,'revision',j.revision,'created_at',j.created_at,'updated_at',j.updated_at,
	  'progress',json_object('summary',p.summary,'next',p.next,'evidence',json(p.evidence_json)),
	  'blockers',json((SELECT json_group_array(json_patch(json_object('id',b.id,'kind',b.kind),
	    CASE WHEN b.kind='job' THEN json_object('job_id',b.target_job) ELSE json_object('text',b.detail) END))
	    FROM job_typed_blockers b WHERE b.project_id=j.project_id AND b.job_id=j.id))),
	  j.updated_at
	FROM jobs j JOIN job_progress p ON p.project_id=j.project_id AND p.job_id=j.id
	WHERE EXISTS(SELECT 1 FROM job_typed_blockers b WHERE b.project_id=j.project_id AND b.job_id=j.id)`,
	`UPDATE job_history SET state_json=json_remove(state_json,'$.progress.blocker')
	WHERE json_valid(state_json) AND json_type(state_json,'$.progress.blocker') IS NOT NULL
	AND EXISTS(SELECT 1 FROM jobs j WHERE j.project_id=job_history.project_id AND j.id=job_history.job_id AND j.revision=job_history.revision)`,
	`DROP TABLE job_blockers`,
}

// The typed blocker conversion cleared current progress without writing the
// matching archive entry. Append that entry only when the legacy blocker is
// the sole difference, preserving the original progress and its attribution.
var typedBlockerProgressUpgrade = []string{
	`INSERT INTO job_progress_history
		(id,project_id,job_id,job_revision,actor_id,worker_id,summary,next,blocker,evidence_json,created_at)
	SELECT 'job_progress_'||lower(hex(randomblob(16))),p.project_id,p.job_id,p.job_revision,
	       'service-job-schema','',p.summary,p.next,p.blocker,p.evidence_json,strftime('%Y-%m-%dT%H:%M:%fZ','now')
	FROM job_progress p
	JOIN job_progress_history h ON h.sequence=(
		SELECT latest.sequence FROM job_progress_history latest
		WHERE latest.project_id=p.project_id AND latest.job_id=p.job_id
		ORDER BY latest.sequence DESC LIMIT 1)
	WHERE p.blocker='' AND h.blocker<>'' AND h.job_revision=p.job_revision
	  AND h.summary=p.summary AND h.next=p.next AND h.evidence_json=p.evidence_json`,
}
