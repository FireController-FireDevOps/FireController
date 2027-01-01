package jobs

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/apiroutes"
	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/inbox"
)

const hostWakeEligible = ` FROM worker_host_wake_claims h
 JOIN worker_wake_locations l ON l.project_id=h.project_id AND l.worker_id=h.worker_id
 JOIN worker_host_wake_approvals a ON a.project_id=h.project_id AND a.worker_id=h.worker_id
 AND a.host=lower(l.host) AND a.target=l.target AND a.generation=h.generation
 WHERE h.project_id=? AND l.kind='codex' AND lower(l.host)=? AND l.actor_worker_id=h.worker_id
 AND NOT EXISTS(SELECT 1 FROM worker_retirements r WHERE r.project_id=h.project_id AND r.worker_id=h.worker_id)
 AND NOT EXISTS(SELECT 1 FROM worker_pause_state p WHERE p.project_id=h.project_id AND p.worker_id=h.worker_id AND p.paused<>0)`

// Event writers use UTC RFC3339Nano (no fractional field for whole seconds
// and no trailing fractional zeroes). Normalize once in the comparison to
// retain exact nanoseconds without SQLite's date rounding.
const hostWakeFreshEvent = `(substr(e.created_at,1,19)||'.'||substr(rtrim(substr(e.created_at,21),'Z')||'000000000',1,9)||'Z')>=?`

func hostWakeCutoff(now time.Time) string {
	return core.ReceiptTimestamp(now.Add(-7 * 24 * time.Hour))
}

// Startup installs this exact partial index before serving requests. Pin it so
// replay and exact revalidation cannot choose a repeated project-wide scan.
const hostWakeNoNewerReady = `NOT EXISTS (SELECT 1 FROM events newer INDEXED BY ` + core.EventJobReadyIndexName + ` WHERE newer.project_id=e.project_id
        AND newer.resource_id=e.resource_id AND newer.event_type='job.ready' AND newer.sequence>e.sequence)`

const hostWakeLiveEvent = ` AND (e.event_type='message.sent' AND EXISTS (
    SELECT 1 FROM inbox_messages m WHERE m.project_id=e.project_id AND m.id=e.resource_id
    AND m.recipient_worker_id=c.worker_id AND NOT EXISTS (
       SELECT 1 FROM inbox_recipient_state s WHERE s.project_id=m.project_id AND s.message_id=m.id
       AND s.worker_id=c.worker_id AND s.acknowledged=1)
    AND ` + inbox.PendingAttentionVisibilitySQL + `)
 OR e.event_type='job.ready' AND EXISTS (
    SELECT 1 FROM jobs j WHERE j.project_id=e.project_id AND j.id=e.resource_id
    AND j.worker_id=c.worker_id AND j.status='active'
    AND ` + hostWakeNoNewerReady + `))`

type hostWakeClaim struct {
	WorkerID        string `json:"worker_id"`
	Kind            string `json:"kind"`
	Target          string `json:"target"`
	ClaimGeneration int64  `json:"claim_generation"`
}

type hostWakeAttentionItem struct {
	hostWakeClaim
	Sequence  int64  `json:"sequence"`
	EventType string `json:"event_type"`
}

type hostWakeAttentionPage struct {
	Items      []hostWakeAttentionItem `json:"items"`
	NextCursor string                  `json:"next_cursor"`
	HasMore    bool                    `json:"has_more"`
}

func getHostWakeAttention(store *core.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		scope, err := apiroutes.Authorize(store, r)
		if err != nil {
			core.WriteError(w, err)
			return
		}
		q, err := core.QueryKeys(r, "invalid_query", "host", "cursor", "limit")
		if err != nil {
			core.WriteError(w, err)
			return
		}
		host := canonicalWakeHost(q.Get("host"))
		limit, err := core.PageLimit(r)
		if err != nil {
			core.WriteError(w, err)
			return
		}
		if !wakeToken(host, 253) {
			core.WriteError(w, core.Fail("validation_failed", "Supply a valid host.", 400))
			return
		}
		value, err := store.ParseCursor(scope, HostWakeFeed(host), q.Get("cursor"))
		if err != nil {
			core.WriteError(w, core.Fail("wake_cursor_unavailable", "The wake cursor is unavailable; start at the current head.", 400))
			return
		}
		var after int64
		if value != "" {
			after, err = strconv.ParseInt(value, 10, 64)
			if err != nil || after < 0 {
				core.WriteError(w, core.Fail("wake_cursor_unavailable", "The wake cursor is unavailable; start at the current head.", 400))
				return
			}
		}
		page, err := readHostWakeAttention(r.Context(), store, scope, host, after, value != "", limit)
		if err != nil {
			core.WriteError(w, err)
			return
		}
		core.WriteJSON(w, 200, page)
	}
}

func getHostWakeClaim(store *core.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		scope, err := apiroutes.Authorize(store, r)
		if err != nil {
			core.WriteError(w, err)
			return
		}
		q, err := core.QueryKeys(r, "invalid_query", "host", "generation", "sequence")
		if err != nil {
			core.WriteError(w, err)
			return
		}
		host, worker := canonicalWakeHost(q.Get("host")), r.PathValue("worker_id")
		generation, err := strconv.ParseInt(q.Get("generation"), 10, 64)
		sequence, seqErr := strconv.ParseInt(q.Get("sequence"), 10, 64)
		if err != nil || seqErr != nil || generation < 1 || sequence <= generation || !validPrimaryID(worker) || !wakeToken(host, 253) {
			core.WriteError(w, core.Fail("validation_failed", "Supply a valid host, worker, claim generation and attention sequence.", 400))
			return
		}
		var claim hostWakeClaim
		err = store.ReadWakeManager(r.Context(), scope, func(ctx context.Context, tx *sql.Tx) error {
			err := tx.QueryRowContext(ctx, `WITH eligible AS (SELECT h.worker_id,h.generation,l.kind,l.target`+hostWakeEligible+` AND h.worker_id=? AND h.generation=?)
 SELECT c.worker_id,c.generation,c.kind,c.target FROM eligible c JOIN events e
 ON e.project_id=? AND e.sequence=? AND json_extract(e.payload_json,'$.recipient_worker_id')=c.worker_id
 WHERE `+hostWakeFreshEvent+hostWakeLiveEvent, scope.ProjectID, host, worker, generation, scope.ProjectID, sequence, hostWakeCutoff(time.Now())).Scan(&claim.WorkerID, &claim.ClaimGeneration, &claim.Kind, &claim.Target)
			if errors.Is(err, sql.ErrNoRows) || err == nil && !validWakeClaim(wakeLocationClaim{Kind: claim.Kind, Host: host, Target: claim.Target}) {
				return core.Fail("wake_claim_unavailable", "The current host wake claim is unavailable.", 404)
			}
			return err
		})
		if err != nil {
			core.WriteError(w, err)
			return
		}
		core.WriteJSON(w, 200, claim)
	}
}

// HostWakeFeed is the signed cursor namespace of one host's attention feed.
func HostWakeFeed(host string) string { return "wake:codex-host:" + strings.ToLower(host) }

// readHostWakeAttention reads enrolled Codex attention after a position. A
// new registration (resume false) starts at the current head with no items.
func readHostWakeAttention(ctx context.Context, store *core.Store, scope core.Scope, host string, after int64, resume bool, limit int) (hostWakeAttentionPage, error) {
	filter := HostWakeFeed(host)
	page := hostWakeAttentionPage{Items: make([]hostWakeAttentionItem, 0)}
	err := store.ReadWakeManager(ctx, scope, func(ctx context.Context, tx *sql.Tx) error {
		var head int64
		if err := tx.QueryRowContext(ctx, `SELECT coalesce(max(sequence),0) FROM events WHERE project_id=?`, scope.ProjectID).Scan(&head); err != nil {
			return err
		}
		// Retention may prune a previously acknowledged event; never roll
		// its cursor backwards. A new registration starts at today's head.
		head = max(head, after)
		if resume {
			rows, err := tx.QueryContext(ctx, `WITH eligible AS (SELECT h.worker_id,h.generation,l.kind,l.target`+hostWakeEligible+`)
 SELECT e.sequence,e.event_type,c.worker_id,c.generation,c.kind,c.target FROM events e
 JOIN eligible c ON c.worker_id=json_extract(e.payload_json,'$.recipient_worker_id')
 WHERE e.project_id=? AND e.sequence>? AND e.sequence<=? AND e.sequence>c.generation
 AND `+hostWakeFreshEvent+hostWakeLiveEvent+`
 ORDER BY e.sequence LIMIT ?`, scope.ProjectID, host, scope.ProjectID, after, head, hostWakeCutoff(time.Now()), limit+1)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var item hostWakeAttentionItem
				if err := rows.Scan(&item.Sequence, &item.EventType, &item.WorkerID, &item.ClaimGeneration, &item.Kind, &item.Target); err != nil {
					return err
				}
				if !validPrimaryID(item.WorkerID) || !validWakeClaim(wakeLocationClaim{Kind: item.Kind, Host: host, Target: item.Target}) || item.ClaimGeneration <= 0 {
					return core.Fail("storage_unavailable", "Stored host wake claim is unavailable.", 500)
				}
				if len(page.Items) == limit {
					page.HasMore = true
					head = page.Items[len(page.Items)-1].Sequence
					break
				}
				page.Items = append(page.Items, item)
			}
			if err := rows.Err(); err != nil {
				return err
			}
		}
		page.NextCursor = store.Cursor(scope, filter, strconv.FormatInt(head, 10))
		return nil
	})
	return page, err
}

// streamHostWakeAttention streams one host's enrolled Codex attention through
// the shared event stream loop: commit hints for project messages and ready
// jobs trigger a durable read, with no polling. cursor comes from a snapshot
// read (GET wake/attention without a cursor). deliver receives the encoded
// page and its next cursor.
func StreamHostWakeAttention(ctx context.Context, store *core.Store, scope core.Scope, host, cursor string, limit int, deliver func(cursor string, data []byte) error, heartbeat func() error) error {
	host = canonicalWakeHost(host)
	if !wakeToken(host, 253) || limit < 1 || limit > 100 {
		return core.Fail("validation_failed", "Supply a valid host and a limit from 1 to 100.", 400)
	}
	value, err := store.ParseCursor(scope, HostWakeFeed(host), cursor)
	if err != nil || value == "" {
		return core.Fail("wake_cursor_unavailable", "The wake cursor is unavailable; start at the current head.", 400)
	}
	return store.StreamHostWakeAttention(ctx, scope, cursor, HostWakeFeed(host), func(after int64) (core.StreamFeedPage, error) {
		page, err := readHostWakeAttention(ctx, store, scope, host, after, true, limit)
		if err != nil {
			return core.StreamFeedPage{}, err
		}
		return core.StreamFeedPage{Cursor: page.NextCursor, HasMore: page.HasMore, Count: len(page.Items), Deliver: func() error {
			data, err := json.Marshal(page)
			if err != nil {
				return core.Fail("stream_failed", "The event batch could not be encoded.", 500)
			}
			return deliver(page.NextCursor, data)
		}}, nil
	}, heartbeat)
}
