package jobs

import (
	"context"
	"database/sql"
	"net/http"
	"strings"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/apiroutes"
	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/inbox"
)

const hostWakeBacklogWorkers = 100

type hostWakeBacklogItem struct {
	hostWakeClaim
	OldestAt             time.Time `json:"oldest_at"`
	ReminderFirstSeconds int       `json:"reminder_first_seconds"`
	ReminderEverySeconds int       `json:"reminder_every_seconds"`
}

type hostWakeBacklogPage struct {
	Items     []hostWakeBacklogItem `json:"items"`
	NextAfter string                `json:"next_after,omitempty"`
}

func getHostWakeBacklog(store *core.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		scope, err := apiroutes.Authorize(store, r)
		if err != nil {
			core.WriteError(w, err)
			return
		}
		query, err := core.QueryKeys(r, "invalid_query", "host", "after")
		if err != nil {
			core.WriteError(w, err)
			return
		}
		host, after := strings.ToLower(query.Get("host")), query.Get("after")
		if !wakeToken(host, 253) || after != "" && !validPrimaryID(after) {
			core.WriteError(w, core.Fail("validation_failed", "Supply a valid host and worker position.", http.StatusBadRequest))
			return
		}
		page := hostWakeBacklogPage{Items: []hostWakeBacklogItem{}}
		now := time.Now()
		err = store.Read(r.Context(), scope, func(ctx context.Context, tx *sql.Tx) error {
			rows, err := tx.QueryContext(ctx, `SELECT h.worker_id,h.generation,l.kind,l.target`+hostWakeEligible+
				` AND h.worker_id>? ORDER BY h.worker_id LIMIT ?`, scope.ProjectID, host, after, hostWakeBacklogWorkers)
			if err != nil {
				return err
			}
			defer rows.Close()
			var claims []hostWakeClaim
			for rows.Next() {
				var claim hostWakeClaim
				if err := rows.Scan(&claim.WorkerID, &claim.ClaimGeneration, &claim.Kind, &claim.Target); err != nil {
					return err
				}
				claims = append(claims, claim)
			}
			if err := rows.Err(); err != nil {
				return err
			}
			firstReminder, reminderEvery := inbox.ReminderCadence(ctx, tx, scope.ProjectID)
			for _, claim := range claims {
				raw, err := inbox.OldestWakeMessage(ctx, tx, scope.ProjectID, claim.WorkerID)
				if err != nil {
					return err
				}
				if raw == "" {
					continue
				}
				oldest, err := time.Parse(time.RFC3339Nano, raw)
				if err != nil {
					return core.Fail("storage_unavailable", "Stored inbox timestamp is unavailable.", 500)
				}
				if now.Sub(oldest) >= firstReminder {
					page.Items = append(page.Items, hostWakeBacklogItem{hostWakeClaim: claim, OldestAt: oldest, ReminderFirstSeconds: int(firstReminder / time.Second), ReminderEverySeconds: int(reminderEvery / time.Second)})
				}
			}
			if len(claims) == hostWakeBacklogWorkers {
				page.NextAfter = claims[len(claims)-1].WorkerID
			}
			return nil
		})
		if err != nil {
			core.WriteError(w, err)
			return
		}
		core.WriteJSON(w, http.StatusOK, page)
	}
}
