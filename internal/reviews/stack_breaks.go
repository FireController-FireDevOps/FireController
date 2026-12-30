package reviews

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/inbox"
)

const stackBreaksPrefix = "reviews:stack_breaks:"

// stackBreak is a PR that isn't based on the PR just before it in its stack.
// before is 0 when nothing in the stack comes before it.
type stackBreak struct{ base, before int64 }

// stackBreakState is kept in the metadata table while a PR stays broken on the
// same base, so its owner is told once.
type stackBreakState struct {
	Base int64 `json:"base"`
	Told bool  `json:"told"`
}

// findStackBreaks applies the queue page's rule (stackBreaks in
// webapp/src/review-workspace.tsx) to nodes in displayed order.
func findStackBreaks(ordered []queueNode, parents map[int64]int64) map[int64]stackBreak {
	open := map[int64]bool{}
	for _, n := range ordered {
		open[n.number] = n.state == "open"
	}
	root := func(number int64) int64 {
		seen := map[int64]bool{}
		for !seen[number] && open[number] && parents[number] != 0 {
			seen[number] = true
			number = parents[number]
		}
		return number
	}
	last := map[int64]int64{}
	breaks := map[int64]stackBreak{}
	for _, n := range ordered {
		if n.state != "open" {
			continue
		}
		stack := root(n.number)
		if base := parents[n.number]; base != 0 && last[stack] != base && (last[stack] != 0 || open[base]) {
			breaks[n.number] = stackBreak{base: base, before: last[stack]}
		}
		last[stack] = n.number
	}
	return breaks
}

// NotifyStackBreaks tells a PR's owner once when it isn't based on the PR just
// before it in its stack. A break must be there on two checks in a row, so
// changing the bases of a stack one by one stays quiet.
func NotifyStackBreaks(ctx context.Context, store *core.Store, now time.Time) error {
	var projects []string
	if err := store.BackgroundRead(ctx, func(ctx context.Context, tx *sql.Tx) error {
		projects = nil
		rows, err := tx.QueryContext(ctx, `SELECT w.project_id FROM review_workspace w
 WHERE NOT EXISTS(SELECT 1 FROM project_archives a WHERE a.project_id=w.project_id) ORDER BY w.project_id`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var project string
			if err := rows.Scan(&project); err != nil {
				return err
			}
			projects = append(projects, project)
		}
		return rows.Err()
	}); err != nil {
		return err
	}
	var failed error
	for _, project := range projects {
		changed := false
		err := store.BackgroundRead(ctx, func(ctx context.Context, tx *sql.Tx) error {
			stored, next, _, err := nextStackBreaks(ctx, tx, project)
			changed = !maps.Equal(stored, next)
			return err
		})
		if err == nil && changed {
			// Read again: the stack may have changed since the scan.
			err = store.BackgroundWrite(ctx, func(ctx context.Context, tx *sql.Tx) error {
				return recordStackBreaks(ctx, tx, project, now)
			})
		}
		failed = errors.Join(failed, err)
	}
	return failed
}

// nextStackBreaks returns the stored state, the state after this check, and
// the breaks behind it. An entry turns Told on the second check in a row.
func nextStackBreaks(ctx context.Context, tx *sql.Tx, project string) (stored, next map[int64]stackBreakState, breaks map[int64]stackBreak, err error) {
	var snapshot string
	if err = tx.QueryRowContext(ctx, `SELECT snapshot_id FROM review_workspace WHERE project_id=?`, project).Scan(&snapshot); err != nil {
		return nil, nil, nil, err
	}
	nodes, repository, err := readQueueNodes(ctx, tx, project, snapshot)
	if err != nil {
		return nil, nil, nil, err
	}
	mode, _, configured, err := queueSortingConfiguration(ctx, tx, project)
	if err != nil {
		return nil, nil, nil, err
	}
	priority, err := ReadQueuePriority(ctx, tx, project)
	if err != nil {
		return nil, nil, nil, err
	}
	nodes = savedQueueNodes(nodes, configured)
	markPriorityNodes(nodes, priority)
	longLived, err := readLongLivedBranches(ctx, tx, project)
	if err != nil {
		return nil, nil, nil, err
	}
	ordered, parents := orderedStack(nodes, repository, mode)
	breaks = findStackBreaks(ordered, stackParents(ordered, parents, longLived))

	var raw string
	err = tx.QueryRowContext(ctx, `SELECT value FROM metadata WHERE key=?`, stackBreaksPrefix+project).Scan(&raw)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, nil, nil, err
	}
	if raw != "" && json.Unmarshal([]byte(raw), &stored) != nil {
		stored = nil // Only a repeated message depends on it.
	}
	next = map[int64]stackBreakState{}
	for number, found := range breaks {
		prior, seen := stored[number]
		next[number] = stackBreakState{Base: found.base, Told: seen && prior.Base == found.base}
	}
	// A PR whose state GitHub hasn't confirmed proves nothing was fixed.
	unknown := map[int64]bool{}
	for _, n := range nodes {
		unknown[n.number] = n.state == "unknown"
	}
	for number, prior := range stored {
		if _, found := next[number]; !found && (unknown[number] || unknown[prior.Base]) {
			next[number] = prior
		}
	}
	return stored, next, breaks, nil
}

func orderedStack(nodes []queueNode, repository int64, mode string) ([]queueNode, map[int64]int64) {
	if mode == "auto" {
		nodes, _, _ = topologyOrders(nodes, repository)
	}
	return nodes, displayParents(nodes, repository)
}

func recordStackBreaks(ctx context.Context, tx *sql.Tx, project string, now time.Time) error {
	stored, next, breaks, err := nextStackBreaks(ctx, tx, project)
	if err != nil {
		return err
	}
	scope := core.Scope{ProjectID: project, PrincipalID: "service-stack-breaks"}
	for number, state := range next {
		found, broken := breaks[number]
		if !broken || !state.Told || stored[number].Told {
			continue
		}
		sent, err := publishStackBreak(ctx, tx, scope, number, found, now)
		if err != nil {
			return err
		}
		// Without an owner it stays unsent, and goes out once there is one.
		state.Told = sent
		next[number] = state
	}
	if maps.Equal(stored, next) {
		return nil
	}
	if len(next) == 0 {
		_, err = tx.ExecContext(ctx, `DELETE FROM metadata WHERE key=?`, stackBreaksPrefix+project)
		return err
	}
	raw, err := json.Marshal(next)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO metadata(key,value) VALUES(?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`, stackBreaksPrefix+project, string(raw))
	return err
}

func publishStackBreak(ctx context.Context, tx *sql.Tx, scope core.Scope, number int64, found stackBreak, now time.Time) (bool, error) {
	worker, err := FollowerNoticeRecipient(ctx, tx, scope.ProjectID, number, false)
	if err != nil || worker == "" {
		return false, err
	}
	var repository string
	if err := tx.QueryRowContext(ctx, `SELECT repository FROM projects WHERE id=?`, scope.ProjectID).Scan(&repository); err != nil {
		return false, err
	}
	problem := fmt.Sprintf("It is based on PR #%d, which doesn't come before it.", found.base)
	if found.before != 0 {
		problem = fmt.Sprintf("It is based on PR #%d, but PR #%d comes just before it.", found.base, found.before)
	}
	body := fmt.Sprintf("PR #%d isn't lined up with the rest of its stack. %s Each PR in a stack should be based on the one before it, so change the base of whichever PR is out of place. This is sent once, not again while it stays the same.\nhttps://github.com/%s/pull/%d",
		number, problem, repository, number)
	id, err := inbox.PublishControllerMessage(ctx, tx, scope, fmt.Sprintf("stack-break:%d:%d:%s", number, found.base, now.UTC().Format(time.RFC3339Nano)), worker, body)
	return id != "", err
}
