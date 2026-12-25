package reviewexec

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/inbox"
	"github.com/FireController-FireDevOps/FireController/internal/reviews"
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
	var stopOnly bool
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
		// A failed attempt may free an existing slot before another
		// configuration change. Retire a contradicted stop notice without
		// discarding a still-accurate reopening notice or sending a new one.
		if !canStart(after.RoundControl) {
			return nil
		}
		// A silent limit change also contradicts any previously announced
		// reopening limit. Retire it without creating a replacement notice.
		stopOnly = before.MaximumUnbounded == after.MaximumUnbounded &&
			(after.MaximumUnbounded || before.Maximum == after.Maximum)
	}
	var available bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM metadata WHERE key='schema:inbox_attention')`).Scan(&available); err != nil || !available {
		return err
	}
	if stopOnly {
		// Retained rounds attention does not have a notice subtype. Match
		// the controller's existing lowered-limit template, not user text
		// or any other subject; the message itself remains in history.
		prefix := fmt.Sprintf("PR #%d %s review rounds: the limit was lowered to ", pull, lane)
		_, err := tx.ExecContext(ctx, `UPDATE inbox_attention AS a SET inactive=1
			WHERE a.project_id=? AND a.pull_number=? AND a.kind=? AND a.lane=? AND a.inactive=0
			AND EXISTS (SELECT 1 FROM inbox_messages m WHERE m.project_id=a.project_id AND m.id=a.message_id
				AND m.origin_kind='controller' AND instr(m.body,?)=1)`,
			scope.ProjectID, pull, inbox.AttentionRounds, channel, prefix)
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
