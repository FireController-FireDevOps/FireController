package reviewexec

import (
	"context"
	"database/sql"
	"errors"
	"strconv"

	"github.com/FireController-FireDevOps/FireController/internal/opvars"
	"github.com/FireController-FireDevOps/FireController/internal/reviews"
	"github.com/FireController-FireDevOps/FireController/internal/settingsmodel"
)

// fullCIStackLimit caps how many queued PRs the stack walk reads at once.
const fullCIStackLimit = 1000

// readFullCIStackDepth reads settings.review.full_ci_stack_depth; 0 means
// every depth.
func readFullCIStackDepth(ctx context.Context, tx *sql.Tx, project string) (int, error) {
	setting, err := opvars.ReadSetting(ctx, tx, project, settingsmodel.FullCIStackDepth)
	if err != nil || setting.Value == "" {
		return 0, err
	}
	n, err := strconv.Atoi(setting.Value)
	if err != nil || n < 0 {
		return 0, nil
	}
	return n, nil
}

// fullCIStackDepths gives each open queued PR its place in its stack: 1 for
// a PR based on its delivery branch, 2 for one based on that PR's branch, and
// so on. Queue adjacency is not ancestry, so it follows base branches to
// same-repository, open, queued PRs. Where that walk stops early (a parent
// that merged, is not queued, or whose branch two PRs share), the PR counts
// from the last parent found, so an unclear stack never holds a run back
// longer than a clear one would.
func fullCIStackDepths(ctx context.Context, tx *sql.Tx, project string, repository int64, queue []int64) (map[int64]int, error) {
	rows, err := tx.QueryContext(ctx, `SELECT v.number,v.base_ref,v.metadata_json FROM review_current_pulls c
 JOIN review_pull_memberships m ON m.project_id=c.project_id AND m.number=c.number AND m.start_revision=c.start_revision
 JOIN review_pull_versions v ON v.project_id=m.project_id AND v.number=m.number AND v.version_revision=m.version_revision
 WHERE c.project_id=? AND v.state='open' AND c.number IN (SELECT value FROM json_each(?)) LIMIT ?`, project, encoded(queue), fullCIStackLimit)
	if err != nil {
		return nil, err
	}
	type pull struct {
		base     string
		branches *reviews.PullBranches
	}
	pulls := map[int64]pull{}
	byBranch := map[string]int64{}
	for rows.Next() {
		var number int64
		var base, metadata string
		if err = rows.Scan(&number, &base, &metadata); err != nil {
			rows.Close()
			return nil, err
		}
		meta, err := reviews.ReadPullMetadata(metadata, "open")
		if err != nil || meta.Branches == nil || meta.Branches.HeadRepositoryID != repository {
			continue
		}
		pulls[number] = pull{base: base, branches: meta.Branches}
		if _, shared := byBranch[meta.Branches.HeadRef]; shared {
			byBranch[meta.Branches.HeadRef] = 0
		} else {
			byBranch[meta.Branches.HeadRef] = number
		}
	}
	if err = errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, err
	}
	depths := make(map[int64]int, len(pulls))
	for number, p := range pulls {
		depth, branch := 1, p.base
		seen := map[int64]bool{number: true}
		for branch != p.branches.DeliveryRef {
			parent := byBranch[branch]
			next, ok := pulls[parent]
			if parent == 0 || !ok || seen[parent] || next.branches.DeliveryRef != p.branches.DeliveryRef {
				break
			}
			seen[parent] = true
			depth++
			branch = next.base
		}
		depths[number] = depth
	}
	return depths, nil
}

// fullCIStackWaiting reports whether the PR's head is waiting for its place
// in its stack before its full run, as the last full-CI pass saw it.
func fullCIStackWaiting(project string, pull int64, head string) bool {
	restacks.mu.Lock()
	defer restacks.mu.Unlock()
	waiting, ok := fullCI.stackWait[fullCIStackKey(project, pull)]
	return ok && waiting == head
}

func fullCIStackKey(project string, pull int64) string {
	return project + "#" + strconv.FormatInt(pull, 10)
}

// addFullCIStackWaits marks items whose current head waits for its place.
func addFullCIStackWaits(ctx context.Context, tx *sql.Tx, project string, items []RoundProgressItem) error {
	for i := range items {
		restacks.mu.Lock()
		_, waiting := fullCI.stackWait[fullCIStackKey(project, items[i].PullNumber)]
		restacks.mu.Unlock()
		if !waiting {
			continue
		}
		var head string
		err := tx.QueryRowContext(ctx, `SELECT v.head_sha FROM review_current_pulls c
 JOIN review_pull_memberships m ON m.project_id=c.project_id AND m.number=c.number AND m.start_revision=c.start_revision
 JOIN review_pull_versions v ON v.project_id=m.project_id AND v.number=m.number AND v.version_revision=m.version_revision
 WHERE c.project_id=? AND c.number=? AND v.state='open'`, project, items[i].PullNumber).Scan(&head)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return err
		}
		items[i].FullCIStackWait = fullCIStackWaiting(project, items[i].PullNumber, head)
	}
	return nil
}
