package reviewexec

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"github.com/FireController-FireDevOps/FireController/internal/core"
)

// roundsLeft is what the rest of a lane's history still says about a limit
// that cannot be read. Every counted review counts as used, readable or not.
type roundsLeft struct {
	control RoundControl
	// known is false when the limit itself was lost.
	known bool
}

// roundsHold finds a lane whose limit, or a grant that waiting work still
// needs, cannot be read.
func roundsHold(ctx context.Context, tx *sql.Tx, project string, pull int64, channel string) (*RecordHold, error) {
	record, err := readRoundRecord(ctx, tx, project, pull, channel)
	if err == nil && !record.Configured {
		// A lane without a control row but with a history lost the row.
		var history bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM review_round_changes WHERE project_id=? AND pull_number=? AND channel=?)`, project, pull, channel).Scan(&history); err != nil || !history {
			return nil, err
		}
		err = roundUnavailable()
	}
	if err == nil {
		err = readPendingGrants(ctx, tx, record.RoundControl)
	}
	if damaged, err := damagedRecord(ctx, err); err != nil || !damaged {
		return nil, err
	}
	hold := RecordHold{ProjectID: project, PullNumber: pull, Record: recordRounds, Channel: channel, Actions: []string{fixSetRounds}}
	kept := keptRows{}
	for _, table := range []string{"review_round_controls", "review_round_changes", "review_round_operation_bindings"} {
		if err := kept.add(ctx, tx, table, `project_id=? AND pull_number=? AND channel=?`, project, pull, channel); err != nil {
			return nil, err
		}
	}
	left, err := readRoundsLeft(ctx, tx, project, pull, channel)
	if err != nil {
		return nil, err
	}
	hold.left, hold.settles, hold.Used = &left, left.known, left.control.Used
	if err := hold.seal(kept); err != nil {
		return nil, err
	}
	return &hold, nil
}

const uncountedBindingSQL = `project_id=? AND pull_number=? AND channel=? AND epoch=? AND NOT EXISTS(SELECT 1 FROM review_round_completions c WHERE c.operation_id=review_round_operation_bindings.operation_id)`

func readPendingGrants(ctx context.Context, tx *sql.Tx, c RoundControl) error {
	rows, err := tx.QueryContext(ctx, `SELECT DISTINCT grant_revision FROM review_round_operation_bindings WHERE `+uncountedBindingSQL+`
 AND EXISTS(SELECT 1 FROM review_operations o WHERE o.id=operation_id AND o.state IN `+roundPendingStates+`)`, c.ProjectID, c.PullNumber, c.Channel, c.Epoch)
	if err != nil {
		return err
	}
	var grants []int64
	for rows.Next() {
		var grant int64
		if err := rows.Scan(&grant); err != nil {
			rows.Close()
			return err
		}
		grants = append(grants, grant)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	for _, grant := range grants {
		_, err := readRoundGrant(ctx, tx, c.ProjectID, c.PullNumber, c.Channel, grant, c.Epoch)
		if errors.Is(err, sql.ErrNoRows) {
			err = roundUnavailable()
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func readRoundsLeft(ctx context.Context, tx *sql.Tx, project string, pull int64, channel string) (roundsLeft, error) {
	var left roundsLeft
	c := &left.control
	// Every change repeats the whole rule, so the newest one is the limit.
	var body, bodyType string
	err := tx.QueryRowContext(ctx, `SELECT typeof(body_json),CAST(body_json AS TEXT) FROM review_round_changes WHERE project_id=? AND pull_number=? AND channel=? ORDER BY revision DESC LIMIT 1`, project, pull, channel).Scan(&bodyType, &body)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return left, err
	}
	if err == nil && bodyType == "text" {
		if latest, _, decodeErr := decodeRoundHistory(body); decodeErr == nil && latest.ProjectID == project && latest.PullNumber == pull && latest.Channel == channel {
			left.control, left.known = latest, true
		}
	}
	var row RoundControl
	var grant, revision int64
	err = scanRoundValues(tx.QueryRowContext(ctx, `SELECT revision,epoch,grant_revision,closed,minimum,maximum,maximum_unbounded,taper,used,dry FROM review_round_controls WHERE project_id=? AND pull_number=? AND channel=?`, project, pull, channel),
		&row.Revision, &row.Epoch, &grant, &row.Closed, &row.Minimum, &row.Maximum, &row.MaximumUnbounded, &row.Taper, &row.Used, &row.Dry)
	if errors.Is(err, sql.ErrNoRows) {
		err = nil
	} else if damaged, failure := damagedRecord(ctx, err); failure != nil {
		return left, failure
	} else if damaged {
		err = nil
	} else {
		if !left.known {
			left.control, left.known = row, true
		}
		if row.Epoch == c.Epoch {
			c.Dry = row.Dry
		}
	}
	if err = tx.QueryRowContext(ctx, `SELECT max(1,
 COALESCE((SELECT max(epoch) FROM review_round_changes WHERE project_id=?1 AND pull_number=?2 AND channel=?3 AND typeof(epoch)='integer'),0)),
 max(COALESCE((SELECT max(revision) FROM review_round_changes WHERE project_id=?1 AND pull_number=?2 AND channel=?3 AND typeof(revision)='integer'),0),
 COALESCE((SELECT revision FROM review_round_controls WHERE project_id=?1 AND pull_number=?2 AND channel=?3 AND typeof(revision)='integer'),0))`, project, pull, channel).Scan(&c.Epoch, &revision); err != nil {
		return left, err
	}
	c.ProjectID, c.PullNumber, c.Channel, c.Revision = project, pull, channel, revision
	if c.Used, err = roundCompletionCount(ctx, tx, project, pull, channel, c.Epoch); err != nil {
		return left, err
	}
	if c.Taper < 1 || c.Taper > 1000 {
		c.Taper = roundTaper(channel)
	}
	c.Dry = min(max(c.Dry, 0), c.Used)
	return left, nil
}

// allowed is how many more reviews the known limit allows, and whether
// the lane was closed.
func (l roundsLeft) allowed() (int64, bool) {
	if l.control.MaximumUnbounded {
		return 1000, l.control.Closed
	}
	more := min(l.control.Maximum-l.control.Used, 1000)
	if more < 1 || l.control.Used >= l.control.Minimum && l.control.Dry >= l.control.Taper {
		return 0, true
	}
	return more, l.control.Closed
}

// rebuildRounds starts the lane's rule again from one new grant, with every
// counted review as used. The damaged rows stay below it, unread from now on.
func rebuildRounds(ctx context.Context, tx *sql.Tx, scope core.Scope, hold RecordHold, more int64, closed bool) (int64, error) {
	at := stamp()
	c := roundRecord{RoundControl: hold.left.control, cumulative: true}
	previousMinimum, known := c.Minimum, hold.left.known
	c.RoundControl = RoundControl{ProjectID: c.ProjectID, PullNumber: c.PullNumber, Channel: c.Channel, Configured: true, Revision: c.Revision + 1, Epoch: c.Epoch, Taper: c.Taper, Used: c.Used, Dry: c.Dry, ActorID: scope.PrincipalID, CreatedAt: at, UpdatedAt: at}
	c.Minimum, c.Maximum = c.Used, c.Used+max(more, 1)
	if known {
		c.Minimum = min(max(previousMinimum, c.Used), c.Maximum)
	}
	if c.Epoch > c.Revision {
		c.Revision = c.Epoch
	}
	fixed := c.Revision
	c.grantRevision = fixed
	if !identifier.MatchString(c.ActorID) {
		return 0, invalid()
	}
	write := func(action string) error {
		if !validRoundControl(c.RoundControl) {
			return invalid()
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO review_round_changes(project_id,pull_number,channel,revision,epoch,action,body_json,worker_id) VALUES(?,?,?,?,?,?,?,?)`, c.ProjectID, c.PullNumber, c.Channel, c.Revision, c.Epoch, action, encodeRoundHistory(c.RoundControl, true), scope.WorkerID); err != nil {
			return err
		}
		return core.AppendEvent(ctx, tx, scope, "reviews.rounds_configured", fmt.Sprintf("%d/%s", c.PullNumber, c.Channel), c.Revision, map[string]any{"pull_number": c.PullNumber, "channel": c.Channel, "revision": c.Revision})
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM review_round_controls WHERE project_id=? AND pull_number=? AND channel=?`, c.ProjectID, c.PullNumber, c.Channel); err != nil {
		return 0, err
	}
	if err := write("grant"); err != nil {
		return 0, err
	}
	if closed {
		c.Revision++
		c.Closed = true
		if err := write("close"); err != nil {
			return 0, err
		}
	}
	if err := storeRoundRecord(ctx, tx, c); err != nil {
		return 0, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE review_round_operation_bindings SET grant_revision=? WHERE `+uncountedBindingSQL, fixed, c.ProjectID, c.PullNumber, c.Channel, c.Epoch); err != nil {
		return 0, err
	}
	_, err := readRoundRecord(ctx, tx, c.ProjectID, c.PullNumber, c.Channel)
	return fixed, err
}

// fixedRoundRevision is where a lane's history starts again after its last
// fix, or 0. The rows below it are kept as they were found.
func fixedRoundRevision(ctx context.Context, q EvidenceQuery, project string, pull int64, channel string) (revision int64, err error) {
	err = q.QueryRowContext(ctx, `SELECT COALESCE(max(round_revision),0) FROM review_record_fixes WHERE project_id=? AND pull_number=? AND record='`+recordRounds+`' AND channel=?`, project, pull, channel).Scan(&revision)
	if err != nil && strings.Contains(err.Error(), "no such table: review_record_fixes") {
		return 0, nil // A backup from before the table.
	}
	return revision, err
}

// settleRounds restores limits that the lane's own history still shows.
func (e *Engine) settleRounds(ctx context.Context, hold RecordHold) error {
	fixed := false
	err := e.store.BackgroundWrite(ctx, func(ctx context.Context, tx *sql.Tx) error {
		fixed = false
		current, err := roundsHold(ctx, tx, hold.ProjectID, hold.PullNumber, hold.Channel)
		if err != nil || current == nil || current.Token != hold.Token || !current.settles {
			return err
		}
		more, shut := current.left.allowed()
		scope := core.Scope{ProjectID: hold.ProjectID, PrincipalID: "review-record-repair"}
		revision, err := rebuildRounds(ctx, tx, scope, *current, more, shut)
		if err != nil {
			return err
		}
		fixed = true
		return insertRecordFix(ctx, tx, recordFix{hold: *current, action: fixCounted, rounds: revision}, stamp())
	})
	if err != nil || !fixed {
		return err
	}
	lane := map[string]string{"cli": "CLI", "hosted": "Hosted"}[hold.Channel]
	e.noteSettled(hold, fmt.Sprintf("FireController could not read how many %s reviews PR #%d has left. It counted them again from the limit and the reviews already done. Nobody needs to do anything. ", lane, hold.PullNumber))
	slog.WarnContext(ctx, "Review limit counted again", "project_id", hold.ProjectID, "pull_number", hold.PullNumber, "channel", hold.Channel)
	e.wakeMergeGate()
	e.wakeScheduling()
	return nil
}
