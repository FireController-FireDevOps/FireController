package core

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
)

// staticNamedCIWatchNotification carries the same timestamp as the committed
// receipt and the destination from revalidated authority, not provider input.
type staticNamedCIWatchNotification struct {
	watch           NamedCIWatch
	project, worker string
}

// settleSealedStaticNamedCIWatch is an inert private composition point. The
// real provider witness is consumed only after current static authority is
// revalidated inside the writer. Every attempt, including a receipt replay,
// requires a fresh witness. Nothing starts, schedules or exposes a watch here.
func (s *Store) settleSealedStaticNamedCIWatch(ctx context.Context, expected staticNamedCIWatch, proof reviewprovider.NamedWaitSuccess) (NamedCIWatch, error) {
	return s.commitStaticNamedCIWatch(ctx, expected, func(identity NamedCIWatchIdentity) bool {
		_, ok := proof.ConsumeExact(identity)
		return ok
	}, func(ctx context.Context, tx *sql.Tx, notice staticNamedCIWatchNotification) error {
		exact := notice.watch.Identity
		body := fmt.Sprintf("PR #%d: CI job %q completed successfully (run %d, attempt %d, job %d).",
			exact.PullNumber, exact.JobName, exact.RunID, exact.Attempt, exact.JobID)
		id, err := publishControllerInboxMessageAt(ctx, tx, Scope{ProjectID: notice.project, PrincipalID: "service-named-ci-watch"},
			"named-ci-watch:settled:"+notice.watch.ID, notice.worker, body, false, *notice.watch.SettledAt)
		if err == nil && id == "" {
			return namedCIWatchNotFound()
		}
		return err
	})
}

func (s *Store) commitStaticNamedCIWatch(ctx context.Context, expected staticNamedCIWatch, consume func(NamedCIWatchIdentity) bool, notify func(context.Context, *sql.Tx, staticNamedCIWatchNotification) error) (NamedCIWatch, error) {

	var watch NamedCIWatch
	err := s.BackgroundWrite(ctx, func(ctx context.Context, tx *sql.Tx) error {
		var prior sql.NullString
		now := time.Now()
		if err := s.revalidateStaticNamedCIWatch(ctx, tx, expected, now, &prior); err != nil {
			return err
		}
		current := expected
		if !consume(current.identity) {
			return Fail("conflict", "Fresh exact named CI settlement evidence is required.", 409)
		}
		watch = NamedCIWatch{ID: current.id, Identity: current.identity, ExpiresAt: current.expiresAt}
		if prior.Valid {
			stamp, err := time.Parse(time.RFC3339Nano, prior.String)
			if err != nil || ReceiptTimestamp(stamp) != prior.String || prior.String >= current.expiresAt || stamp.After(now) {
				return Fail("storage_unavailable", "Stored named CI settlement receipt is invalid.", 500)
			}
			watch.SettledAt = &prior.String
			return nil
		}
		stamp := ReceiptTimestamp(now)
		result, err := tx.ExecContext(ctx, `UPDATE named_ci_watches SET settled_at=?
 WHERE id=? AND instance_id=? AND project_id=? AND worker_id=? AND credential_id=? AND expires_at=? AND settled_at IS NULL`,
			stamp, current.id, current.instance, current.project, current.worker, current.credential, current.expiresAt)
		if err != nil {
			return err
		}
		n, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if n != 1 {
			return namedCIWatchNotFound()
		}
		// Keep the returned receipt independent of mutations to notifier input.
		watch.SettledAt = &stamp
		notice := watch
		noticeStamp := stamp
		notice.SettledAt = &noticeStamp
		return notify(ctx, tx, staticNamedCIWatchNotification{notice, current.project, current.worker})
	})
	if err != nil {
		return NamedCIWatch{}, err
	}
	return watch, nil
}
