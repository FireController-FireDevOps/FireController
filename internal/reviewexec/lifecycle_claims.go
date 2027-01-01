package reviewexec

import (
	"context"
	"database/sql"

	"github.com/FireController-FireDevOps/FireController/internal/core"
)

// lifecycleStored holds the rows one lane's claims start from: the projects,
// their configurations and the pull requests each may refresh. Every claim
// loop polls each second, but the rows change only with a commit, so they are
// read again only when the store's change mark moves. Reading them on every
// poll was a quarter of the controller's CPU (22 Dec 2026).
type lifecycleStored struct {
	mark     core.ChangeMark
	last     string
	projects []lifecycleClaimProject
	pulls    map[string]lifecyclePullList
}

type lifecycleClaimProject struct {
	id, repositoryName   string
	revision, repository int64
	config               Configuration
	invalid              bool
}

type lifecyclePullList struct {
	numbers              []int64
	blockerOnly, waiting map[int64]bool
}

// lifecycleClaims returns the lane's stored rows. The caller holds s.claim.
func (e *Engine) lifecycleClaims(ctx context.Context, s *lifecycleSchedule, lane lifecycleLane, last string) (*lifecycleStored, error) {
	mark, err := e.store.ChangeMark(ctx)
	if err != nil {
		return nil, err
	}
	if stored := s.stored[lane]; stored != nil && stored.mark == mark && stored.last == last {
		return stored, nil
	}
	s.stored[lane] = nil
	stored := &lifecycleStored{mark: mark, last: last, pulls: map[string]lifecyclePullList{}}
	err = e.readAdmission(ctx, func(ctx context.Context, tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `SELECT p.id,c.revision,c.body_json,p.github_repository_id,p.repository FROM projects p JOIN review_execution_config c ON c.project_id=p.id AND c.revision=(SELECT MAX(current.revision) FROM review_execution_config current WHERE current.project_id=p.id) ORDER BY (p.id<=?),p.id LIMIT 64`, last)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var p lifecycleClaimProject
			var body any
			if err = rows.Scan(&p.id, &p.revision, &body, &p.repository, &p.repositoryName); err != nil {
				return err
			}
			p.config, err = readLifecycleConfigurationBody(ctx, tx, p.id, body)
			p.invalid = err != nil
			stored.projects = append(stored.projects, p)
		}
		return rows.Err()
	})
	if err != nil {
		return nil, err
	}
	s.stored[lane] = stored
	return stored, nil
}

// lifecyclePulls lists the queued pull requests in order, then those only a
// job's typed blocker waits on.
func (e *Engine) lifecyclePulls(ctx context.Context, stored *lifecycleStored, p lifecycleClaimProject, lane lifecycleLane) (lifecyclePullList, error) {
	if pulls, ok := stored.pulls[p.id]; ok {
		return pulls, nil
	}
	pulls := lifecyclePullList{blockerOnly: map[int64]bool{}, waiting: map[int64]bool{}}
	err := e.readAdmission(ctx, func(ctx context.Context, tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `WITH queued AS (
	SELECT c.number,q.key FROM json_each(?2) q JOIN review_current_pulls c ON c.project_id=?1 AND c.number=q.value
	WHERE NOT EXISTS (SELECT 1 FROM review_current_retired r WHERE r.project_id=c.project_id AND r.number=c.number)
), waiting AS (
	SELECT b.target_pull AS number,max(b.kind=?5) AS usable FROM job_typed_blockers b
	JOIN jobs j ON j.project_id=b.project_id AND j.id=b.job_id
	WHERE ?3 AND b.project_id=?1 AND b.target_repository=?4 AND b.kind IN ('pr_merged','ci') AND j.status<>'completed'
	AND NOT EXISTS(SELECT 1 FROM project_archives a WHERE a.project_id=b.project_id)
	GROUP BY b.target_pull
)
SELECT q.number,0 AS standalone,q.key,coalesce(w.usable,0) AS usable FROM queued q LEFT JOIN waiting w ON w.number=q.number
UNION ALL SELECT number,1,number,usable FROM waiting WHERE number NOT IN (SELECT number FROM queued)
ORDER BY standalone,key`, p.id, encoded(p.config.Queue), e.pullBlockerObserver != nil, p.repository, lifecycleBlockerKind(lane))
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var n, order int64
			var standalone, usable bool
			if err = rows.Scan(&n, &standalone, &order, &usable); err != nil {
				return err
			}
			pulls.numbers = append(pulls.numbers, n)
			pulls.blockerOnly[n] = standalone
			if usable {
				pulls.waiting[n] = true
			}
		}
		return rows.Err()
	})
	if err != nil {
		return lifecyclePullList{}, err
	}
	stored.pulls[p.id] = pulls
	return pulls, nil
}
