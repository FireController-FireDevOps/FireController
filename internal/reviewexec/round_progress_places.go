package reviewexec

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
)

// placeHolds are the selection holds tied to a PR's head that let later PRs go
// first, so a PR held on one has no place in the queue. The lane names the hold
// instead. Every other hold is read from its own current record.
var placeHolds = []string{
	"predecessor_unfinished", "predecessor_parent_moved", "predecessor_identity_changed", "predecessor_unavailable",
	"parent_moved", "parent_unavailable", "parent_identity_changed", "parent_ambiguous", "project_file_limit",
}

// addWaitingPlaces numbers the lanes that wait for a review, in queue order,
// whether or not a request has been accepted yet (Ben, 25 Dec 2026). A PR that
// cannot take its turn (paused, held, owing fixes, under review or finished) is
// skipped, as dispatch skips it. A zero grant needs only the presence of
// a place for one channel, so skip ranking the other PRs during that write.
// An unreadable record never proves that a place exists.
func (e *Engine) addWaitingPlaces(ctx context.Context, tx *sql.Tx, project string, c Configuration, items []RoundProgressItem, onlyChannel string) {
	if c.Paused {
		return
	}
	order, err := orderedConfiguredQueue(ctx, tx, project, c)
	if err != nil {
		return
	}
	last := -1
	rows := make(map[int64]int, len(items))
	for i, item := range items {
		rows[item.PullNumber] = i
		last = max(last, slices.Index(order, item.PullNumber))
	}
	if last < 0 {
		return
	}
	order = order[:last+1]
	var snapshot string
	var repository int64
	if err = tx.QueryRowContext(ctx, `SELECT w.snapshot_id,p.github_repository_id FROM review_workspace w JOIN projects p ON p.id=w.project_id WHERE w.project_id=?`, project).Scan(&snapshot, &repository); err != nil {
		return
	}
	pulls, err := readLocalQueuePulls(ctx, tx, project, snapshot, order)
	if err != nil {
		return
	}
	scheduling, err := readScheduling(ctx, tx, project)
	if err != nil {
		return
	}
	for _, channel := range c.Channels {
		if onlyChannel != "" && onlyChannel != channel {
			continue
		}
		held, err := latestPlaceHolds(ctx, tx, project, channel)
		if err != nil {
			return
		}
		automatic := channel == "hosted" && scheduling.AutomaticHosted || channel == "cli" && scheduling.AutomaticCLI
		var place, behind int64
		for _, number := range order {
			pull, known := pulls[number]
			if !known || pull.state == "unknown" {
				break // Nothing proves whether this PR goes first.
			}
			if _, asked := rows[number]; onlyChannel != "" && !asked {
				continue
			}
			if pull.state != "open" || pull.draft || held[number] == pull.head {
				continue
			}
			waits, err := laneWaits(ctx, tx, project, repository, number, channel, automatic)
			if ctx.Err() != nil {
				return
			}
			if err != nil || !waits {
				continue // What stops this read also stops dispatch.
			}
			place++
			if row, asked := rows[number]; asked {
				for i := range items[row].Channels {
					if lane := &items[row].Channels[i]; lane.Channel == channel {
						lane.Place, lane.PlaceBehind = place, behind
					}
				}
			}
			behind = number
		}
	}
}

// laneWaits says whether this lane is waiting for its turn: it has an accepted
// request that nothing of its own delays, or automatic planning will request
// its next review.
func laneWaits(ctx context.Context, tx *sql.Tx, project string, repository, number int64, channel string, automatic bool) (bool, error) {
	paused, err := readPullScheduling(ctx, tx, project, number)
	if err != nil || paused.Paused {
		return false, err
	}
	var started, delayed, queued bool
	if err = tx.QueryRowContext(ctx, `SELECT coalesce(max(o.state<>'queued'),0),
 coalesce(max(o.state='queued' AND (coalesce(w.paused,0)=1 OR sr.operation_id IS NOT NULL AND julianday(sr.retry_not_before)>julianday(?))),0),
 coalesce(max(o.state='queued'),0)
 FROM review_operations o LEFT JOIN review_operation_waits w ON w.operation_id=o.id LEFT JOIN review_source_retries sr ON sr.operation_id=o.id
 WHERE o.project_id=? AND o.pull_number=? AND o.channel=? AND o.state IN ('queued','preparing','posting','active','uncertain')`,
		stamp(), project, number, channel).Scan(&started, &delayed, &queued); err != nil || started || delayed {
		return false, err
	}
	// Like dispatch, pass over an earlier result that cannot be read.
	progress, _, err := owedReviewProgress(ctx, tx, project, repository, number, channel)
	if err != nil || progress.RoundsConfigured && progress.RoundsComplete {
		return false, err
	}
	if queued {
		return true, nil
	}
	if !automatic || progress.Pending || !progress.RoundsConfigured && progress.Covered {
		return false, nil
	}
	selection, err := nextReviewSelection(ctx, tx, project, channel, number)
	return selection == "automatic", err
}

// latestPlaceHolds returns the head each PR was held at by the lane's latest
// selection walk, for the holds in placeHolds.
func latestPlaceHolds(ctx context.Context, tx *sql.Tx, project, channel string) (map[int64]string, error) {
	held := make(map[int64]string)
	var body string
	err := tx.QueryRowContext(ctx, `SELECT body FROM review_selection_decision_history WHERE project_id=? AND channel=? AND phase='selection' ORDER BY sequence DESC LIMIT 1`, project, channel).Scan(&body)
	if errors.Is(err, sql.ErrNoRows) {
		return held, nil
	}
	if err != nil {
		return nil, err
	}
	var decision SelectionDecision
	if json.Unmarshal([]byte(body), &decision) != nil {
		return held, nil
	}
	for _, c := range decision.Candidates {
		if c.Outcome == "held" && slices.Contains(placeHolds, c.Reason) && sha.MatchString(c.HeadSHA) {
			held[c.PullNumber] = c.HeadSHA
		}
	}
	return held, nil
}
