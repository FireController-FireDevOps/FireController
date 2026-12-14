package reviewexec

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/benhook1013/FireController/internal/core"
	"github.com/benhook1013/FireController/internal/inbox"
	"github.com/benhook1013/FireController/internal/reviews"
)

// notifyRoundChange tells a PR lane's review worker about a round change that
// alters its next step: the lane closed, reopened, or its limit lowered to or
// below the rounds already taken. Other changes stay silent. The notice is a
// "rounds" attention, so a newer one for the same lane supersedes an older
// pending one and the worker reads only the latest state. The worker that
// made the change is not told about it.
func notifyRoundChange(ctx context.Context, tx *sql.Tx, scope core.Scope, pull int64, channel string, before, after roundRecord) error {
	occupied, err := roundOccupied(ctx, tx, after, "")
	if err != nil {
		return err
	}
	taken := after.Used + occupied
	// A grant changes the limit, not the operations bound to this epoch.
	// Compare both revisions against the same actual occupancy.
	canStart := func(c RoundControl) bool {
		return checkRoundOpen(c) == nil && (!c.Configured || roundHasCapacity(c, occupied))
	}
	lane := map[string]string{"cli": "CLI", "hosted": "Hosted"}[channel]
	var body string
	switch {
	case after.Closed && !before.Closed:
		body = fmt.Sprintf("PR #%d %s review rounds: the lane was closed. No new %s review will start; reviews already running still finish.", pull, lane, lane)
	case !canStart(before.RoundControl) && canStart(after.RoundControl):
		limit := "no round limit"
		if !after.MaximumUnbounded {
			limit = fmt.Sprintf("a limit of %d total with %d taken", after.Maximum, taken)
		}
		body = fmt.Sprintf("PR #%d %s review rounds: the lane was reopened, with %s.", pull, lane, limit)
	case !after.Closed && !after.MaximumUnbounded && (before.MaximumUnbounded || after.Maximum < before.Maximum) && after.Maximum <= taken:
		body = fmt.Sprintf("PR #%d %s review rounds: the limit was lowered to %d total with %d taken, so no new %s review will start.", pull, lane, after.Maximum, taken, lane)
	case before.Closed && !after.Closed:
		// The explicit closure is gone, but an occupied lane still has
		// no new slot to announce. Only retire the old notice.
	default:
		// Occupancy may have fallen since a stop notice was sent. An
		// increase can now leave both revisions open without a new notice.
		if !canStart(after.RoundControl) || before.MaximumUnbounded || (!after.MaximumUnbounded && after.Maximum <= before.Maximum) {
			return nil
		}
	}
	var available bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM metadata WHERE key='schema:inbox_attention')`).Scan(&available); err != nil || !available {
		return err
	}
	// Retire the previous subject regardless of who received it. The
	// retained message stays intact and any replacement goes to the
	// current recipient in this same transaction.
	if _, err := tx.ExecContext(ctx, `UPDATE inbox_attention SET inactive=1
		WHERE project_id=? AND pull_number=? AND kind=? AND lane=? AND inactive=0`,
		scope.ProjectID, pull, inbox.AttentionRounds, channel); err != nil {
		return err
	}
	if body == "" {
		return nil
	}
	recipient, err := reviews.FollowerNoticeRecipient(ctx, tx, scope.ProjectID, pull, false)
	if err != nil || recipient == "" {
		return err
	}
	if recipient == scope.WorkerID {
		return nil
	}
	body += fmt.Sprintf(" Read the current state with `reviews rounds read --pr %d --channel %s`.", pull, channel)
	key := fmt.Sprintf("review-rounds:%d:%s:%d", pull, channel, after.Revision)
	_, err = inbox.PublishControllerAttention(ctx, tx, scope, key, recipient, body, inbox.Attention{PullNumber: pull, Lane: channel, Kind: inbox.AttentionRounds})
	return err
}
