package jobs

import (
	"context"
	"database/sql"
	"github.com/FireController-FireDevOps/FireController/internal/core"
)

// A change entry is active authored state, not a history archive. An explicit
// empty summary withdraws the job's entries. A correction keeps the original
// date (or the oldest date proved by the surviving contiguous history).
const jobChangeEntriesTableSQL = `CREATE TABLE job_change_entries (
 project_id TEXT NOT NULL,
 job_id TEXT NOT NULL,
 title TEXT NOT NULL CHECK(title<>''),
 body TEXT NOT NULL CHECK(body<>''),
 first_revision INTEGER NOT NULL CHECK(first_revision>=1),
 last_revision INTEGER NOT NULL CHECK(last_revision>=first_revision),
 original_at TEXT NOT NULL,
 at_is_latest_possible_start INTEGER NOT NULL CHECK(at_is_latest_possible_start IN (0,1)),
 PRIMARY KEY(project_id,job_id,title),
 FOREIGN KEY(project_id,job_id) REFERENCES job_summaries(project_id,job_id) ON DELETE CASCADE
)`

// The independent job changes domain upgrades existing jobs v14. Missing intermediate revisions may
// hide a withdrawal. Only the terminal contiguous suffix can prove activity;
// its dates are upper bounds until a retained clear or revision one proves the
// start of the current epoch. Retention and publication pins are untouched.
var JobChangesStep = []string{
	jobChangeEntriesTableSQL,
	`WITH ordered AS (
 SELECT h.*,lag(h.revision,1,0) OVER(PARTITION BY h.project_id,h.job_id ORDER BY h.revision) AS previous
 FROM job_summary_history h JOIN job_summaries c
 ON c.project_id=h.project_id AND c.job_id=h.job_id AND h.revision<=c.revision
), frontier AS (
 SELECT project_id,job_id,
 max(CASE WHEN revision<>previous+1 THEN revision ELSE 1 END) AS start_revision,
 max(CASE WHEN title='' AND body='' THEN revision ELSE 0 END) AS clear_revision
 FROM ordered GROUP BY project_id,job_id
), active AS (
 SELECT o.*,CASE WHEN f.start_revision>1 AND f.clear_revision<f.start_revision THEN 1 ELSE 0 END AS uncertain,
 row_number() OVER(PARTITION BY o.project_id,o.job_id,o.title ORDER BY o.revision) AS first_rank,
 row_number() OVER(PARTITION BY o.project_id,o.job_id,o.title ORDER BY o.revision DESC) AS last_rank
 FROM ordered o JOIN frontier f USING(project_id,job_id)
 WHERE o.revision>=f.start_revision AND o.revision>f.clear_revision AND o.title<>''
)
INSERT INTO job_change_entries(project_id,job_id,title,body,first_revision,last_revision,original_at,at_is_latest_possible_start)
SELECT a.project_id,a.job_id,a.title,b.body,a.revision,b.revision,a.created_at,a.uncertain
FROM active a JOIN active b USING(project_id,job_id,title) WHERE a.first_rank=1 AND b.last_rank=1`,
}

const JobChangesDomain = "job_change_entries"

func JobChangesSchemaSQL() []string { return []string{jobChangeEntriesTableSQL} }
func ensureJobChangesSchema(ctx context.Context, store *core.Store) error {
	return store.EnsureCurrentSchemaWithInstall(ctx, JobChangesDomain, 1,
		[]core.SchemaObject{{Type: "table", Name: "job_change_entries", Table: "job_change_entries", SQL: jobChangeEntriesTableSQL}},
		matchJobsDDL, func(ctx context.Context, conn *sql.Conn) error {
			_, err := conn.ExecContext(ctx, JobChangesStep[1])
			return err
		}, nil)
}
