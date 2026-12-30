package reviewexec

import (
	"context"
	"database/sql"
	"errors"
	"math"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
)

// checkHostedChatCooldown derives a shared negative gate from the existing
// canonical, capture-bound ledger. It neither creates quota nor refreshes old
// provider timestamps. Account aliases do not cross this explicit account scope.
func checkHostedChatCooldown(ctx context.Context, q EvidenceQuery, provider, account string, posting, bot reviewprovider.Author, now time.Time) error {
	// Bound active candidates, not retained history. Invalid JSON/deadlines remain
	// candidates and fail closed in canonical validation rather than disappearing.
	// SQLite date conversion rounds subsecond values; include a one-second
	// overlap and compare the exact canonical Go timestamp below.
	rows, err := q.QueryContext(ctx, `SELECT a.project_id,a.id FROM review_execution_attempts a JOIN review_hosted_preflight p ON p.attempt_id=a.id WHERE a.provider=? AND a.account=? AND CASE WHEN json_valid(p.body_json) THEN json_extract(p.body_json,'$.input.observation.Reason')=? AND (julianday(json_extract(p.body_json,'$.input.observation.RetryNotBefore')) IS NULL OR julianday(json_extract(p.body_json,'$.input.observation.RetryNotBefore'))>julianday(?,'-1 second')) ELSE 1 END LIMIT 101`, provider, account, reviewprovider.HostedChatCooldownReason, now.Format(time.RFC3339Nano))
	if err != nil {
		return err
	}
	var owners [][2]string
	for rows.Next() {
		var owner [2]string
		if err := rows.Scan(&owner[0], &owner[1]); err != nil {
			rows.Close()
			return err
		}
		owners = append(owners, owner)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	if len(owners) > 100 {
		return hostedAllowanceUnavailable()
	}
	blocked := false
	for _, owner := range owners {
		a, err := readAttempt(ctx, q, owner[0], owner[1])
		if err != nil {
			return err
		}
		o, err := readOperationBase(ctx, q, owner[0], a.OperationID)
		if err != nil {
			return err
		}
		record, err := readHostedAllowanceRecord(ctx, q, o, a)
		if err != nil {
			return err
		}
		query, err := readHostedQuery(ctx, q, a, o)
		if err != nil {
			return err
		}
		if a.Provider != provider || a.Account != account {
			return hostedAllowanceUnavailable()
		}
		observation := record.Input.Observation
		if observation.Reason == reviewprovider.HostedChatCooldownReason && observation.RetryNotBefore.After(now) && query.PostingActor.ID == posting.ID && query.PostingActor.Kind == posting.Kind && query.ProviderActor.ID == bot.ID && query.ProviderActor.Kind == bot.Kind {
			blocked = true
		}
	}
	if blocked {
		return sourceHold("hosted_chat_cooldown")
	}
	return nil
}

// hostedChatCooldownUntil returns the latest live CodeRabbit chat cooldown
// deadline proven for this provider account, or the zero time. The chat limit
// counts every comment the account posts in CodeRabbit threads across all of
// its repositories, so it holds every project's Hosted lane on that account,
// not only the PR whose query met it (12 Dec 2026, FireMUD #3461).
func hostedChatCooldownUntil(ctx context.Context, q EvidenceQuery, provider, account string, now time.Time) (time.Time, error) {
	var latest sql.NullString
	err := q.QueryRowContext(ctx, `SELECT max(json_extract(p.body_json,'$.input.observation.RetryNotBefore')) FROM (SELECT attempt_id,body_json FROM review_hosted_preflight INDEXED BY review_hosted_preflight_chat_cooldown WHERE `+core.ReviewHostedPreflightReasonSQL+`='`+reviewprovider.HostedChatCooldownReason+`') p CROSS JOIN review_execution_attempts a ON a.id=p.attempt_id WHERE a.provider=? AND a.account=? AND julianday(json_extract(p.body_json,'$.input.observation.RetryNotBefore'))>julianday(?,'-1 second')`, provider, account, now.Format(time.RFC3339Nano)).Scan(&latest)
	if err != nil || !latest.Valid {
		return time.Time{}, err
	}
	until, err := time.Parse(time.RFC3339Nano, latest.String)
	if err != nil {
		return time.Time{}, hostedAllowanceUnavailable()
	}
	if !until.After(now) {
		return time.Time{}, nil
	}
	return until, nil
}

// hostedChatRefusedUnposted reports whether a live chat cooldown stopped the
// attempt with no review comment posted: before it asked CodeRabbit anything,
// or in the final check just before posting. An attempt whose own question met
// the limit waits on its stated deadline instead (persistCooldown).
func hostedChatRefusedUnposted(ctx context.Context, q EvidenceQuery, o Operation, a Attempt, posting bool, state, reason string) (bool, error) {
	if o.Channel != "hosted" || reason != hostedChatGateHold || o.AttemptID != a.ID || a.ExternalID != "" {
		return false, nil
	}
	if posting {
		return state == "failed", nil
	}
	if state != "held" || a.Anchor != nil || a.Intent != "" {
		return false, nil
	}
	var asked bool
	err := q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM review_hosted_allowance_queries WHERE attempt_id=?)`, a.ID).Scan(&asked)
	return !asked, err
}

// historicalChatRefusedOperation attributes an admitted Hosted attempt that
// the final check refused for a live chat cooldown: its review comment was
// prepared but never posted, so its request went back to the queue.
func historicalChatRefusedOperation(ctx context.Context, q EvidenceQuery, o Operation, a Attempt) (Operation, error) {
	if o.Channel != "hosted" || a.OperationID != o.ID || a.ProjectID != o.ProjectID || a.ID == o.AttemptID || a.State != "failed" || a.Revision != 3 || a.Anchor == nil || a.Intent == "" || a.ExternalID != "" {
		return Operation{}, waitUnavailable()
	}
	var refused bool
	if err := q.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM review_execution_transitions WHERE attempt_id=?1)=3
		AND EXISTS(SELECT 1 FROM review_execution_transitions WHERE attempt_id=?1 AND revision=1 AND state='preparing' AND external_id='')
		AND EXISTS(SELECT 1 FROM review_execution_transitions WHERE attempt_id=?1 AND revision=2 AND state='posting' AND external_id='')
		AND EXISTS(SELECT 1 FROM review_execution_transitions WHERE attempt_id=?1 AND revision=3 AND state='failed' AND reason=?2 AND external_id='')
		AND NOT EXISTS(SELECT 1 FROM review_execution_reservations WHERE attempt_id=?1)
		AND NOT EXISTS(SELECT 1 FROM review_execution_evidence WHERE attempt_id=?1)
		AND NOT EXISTS(SELECT 1 FROM review_hosted_submission_evidence WHERE attempt_id=?1)`, a.ID, hostedChatGateHold).Scan(&refused); err != nil {
		return Operation{}, err
	}
	if !refused {
		return Operation{}, waitUnavailable()
	}
	o.AttemptID, o.State, o.Reason, o.Wait = a.ID, a.State, hostedChatGateHold, nil
	return o, nil
}

// requeueChatStops puts automatic requests that an earlier release stopped for
// the chat limit, before asking or posting anything, back in the queue at
// startup. That release retried them itself; this one never leaves such a stop
// behind. Remove it once no release that does can be rolled back to.
func (e *Engine) requeueChatStops(ctx context.Context) error {
	return e.store.BackgroundWrite(ctx, func(ctx context.Context, tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `SELECT o.project_id,o.id FROM review_operations o INDEXED BY review_operations_pending
			WHERE o.state='held' AND o.channel='hosted' AND o.reason=? AND o.attempt_id<>''
			AND EXISTS(SELECT 1 FROM review_selections s JOIN review_automatic_selections a ON a.selection_id=s.id AND a.project_id=s.project_id
				WHERE s.operation_id=o.id AND s.project_id=o.project_id)
			AND NOT EXISTS(SELECT 1 FROM review_operations n WHERE n.project_id=o.project_id AND n.pull_number=o.pull_number AND n.channel=o.channel
				AND n.id<>o.id AND julianday(n.created_at)>=julianday(o.created_at))
			ORDER BY o.created_at,o.id`, hostedChatGateHold)
		if err != nil {
			return err
		}
		defer rows.Close()
		var stops [][2]string
		for rows.Next() {
			var stop [2]string
			if err := rows.Scan(&stop[0], &stop[1]); err != nil {
				return err
			}
			stops = append(stops, stop)
		}
		if err := errors.Join(rows.Err(), rows.Close()); err != nil {
			return err
		}
		for _, stop := range stops {
			o, err := readOperationBase(ctx, tx, stop[0], stop[1])
			if err != nil {
				return err
			}
			a, err := readAttempt(ctx, tx, stop[0], o.AttemptID)
			if err != nil {
				return err
			}
			detached := o
			detached.AttemptID = ""
			// Only a stop proven unused goes back; any other stays reported.
			if _, unused, err := historicalUnusedPreparationOperation(ctx, tx, detached, a, true); err != nil || !unused || o.Wait != nil || o.Revision == math.MaxInt64 {
				var refusal *core.Error
				if err != nil && !errors.As(err, &refusal) {
					return err
				}
				continue
			}
			if err := e.requeueUnusedPreparation(ctx, tx, o); err != nil {
				return err
			}
		}
		return nil
	})
}
