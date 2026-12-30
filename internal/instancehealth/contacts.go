package instancehealth

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/inbox"
)

const contactMissingKind = "contact_missing"

// contactGrace leaves time to set up a new project or hand the role over.
const contactGrace = time.Hour

// missingCoordinators finds projects whose coordinator role nobody holds. A
// retired holder counts as nobody. The operators hear, as the next in line: the
// project has no one to tell. A project without an active worker has nobody who
// could hold the role, so only its home page says so.
func (m *Monitor) missingCoordinators(ctx context.Context, tx *sql.Tx, now time.Time) (finding, error) {
	f := finding{kind: contactMissingKind, ok: true, keep: map[string]bool{}}
	rows, err := tx.QueryContext(ctx, `SELECT p.id,p.name FROM projects p
 WHERE NOT EXISTS(SELECT 1 FROM project_archives a WHERE a.project_id=p.id)
 AND EXISTS(SELECT 1 FROM workers w WHERE w.project_id=p.id AND NOT EXISTS(SELECT 1 FROM worker_retirements x WHERE x.project_id=w.project_id AND x.worker_id=w.id))
 AND NOT EXISTS(SELECT 1 FROM project_roles r WHERE r.project_id=p.id AND r.role=? AND coalesce(r.worker_id,'')<>''
  AND NOT EXISTS(SELECT 1 FROM worker_retirements x WHERE x.project_id=r.project_id AND x.worker_id=r.worker_id))
 ORDER BY p.id`, inbox.RoleCoordinator)
	if err != nil {
		return f, err
	}
	defer rows.Close()
	missing := map[string]time.Time{}
	for rows.Next() {
		var project, name string
		if err := rows.Scan(&project, &name); err != nil {
			return f, err
		}
		since, seen := m.noCoordinator[project]
		if !seen {
			since = now
		}
		missing[project] = since
		if now.Sub(since) < contactGrace {
			// An issue already open stays open through a restart.
			f.keep[project] = true
			continue
		}
		f.problems = append(f.problems, observation{kind: contactMissingKind, subject: project, severity: "warning", detail: fmt.Sprintf(
			"%s has no coordinator, so messages to its coordinator are refused and alerts that nobody else owns reach no one there. Ask a manager of that project to set one on a worker’s page or with project_role_set.", short(name, 100))})
	}
	if err := rows.Err(); err != nil {
		return f, err
	}
	m.noCoordinator = missing
	return f, nil
}
