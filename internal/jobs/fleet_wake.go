package jobs

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"sort"
	"strconv"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/apiroutes"
	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/workermodel"
)

const fleetWakeScanLimit = 10000

type fleetWakeItem = workermodel.FleetWakeReportItem

type fleetWakeReport = workermodel.FleetWakeReport

func getFleetWakeReport(store *core.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		scope, err := apiroutes.Authorize(store, r)
		if err != nil {
			core.WriteError(w, err)
			return
		}
		q, err := core.QueryKeys(r, "invalid_query", "hours", "limit", "worker_id")
		if err != nil {
			core.WriteError(w, err)
			return
		}
		hours, limit := 24, 50
		if q.Has("hours") {
			hours, err = strconv.Atoi(q.Get("hours"))
		}
		if err == nil && q.Has("limit") {
			limit, err = strconv.Atoi(q.Get("limit"))
		}
		worker := q.Get("worker_id")
		if err != nil || q.Has("hours") && strconv.Itoa(hours) != q.Get("hours") || q.Has("limit") && strconv.Itoa(limit) != q.Get("limit") || hours < 1 || hours > 168 || limit < 1 || limit > 100 || q.Has("worker_id") && !workermodel.ValidFleetWakeWorkerSelector(worker) {
			core.WriteError(w, core.Fail("invalid_query", "Use hours 1–168, limit 1–100 and an optional worker ID.", 400))
			return
		}
		result, err := readFleetWakeReport(r.Context(), store, scope, worker, hours, limit, time.Now().UTC())
		if err != nil {
			core.WriteError(w, err)
			return
		}
		core.WriteJSON(w, 200, result)
	}
}

// This is a projection of retained attention causes, never a delivery ledger.
// Limit the indexed project suffix before joining/filtering it, including when
// a worker filter is supplied, so a quiet worker cannot trigger an unbounded scan.
func readFleetWakeReport(ctx context.Context, store *core.Store, scope core.Scope, worker string, hours, limit int, now time.Time) (fleetWakeReport, error) {
	since := now.Add(-time.Duration(hours) * time.Hour)
	result := fleetWakeReport{ProjectID: scope.ProjectID, Since: since.Format(time.RFC3339Nano), Until: now.Format(time.RFC3339Nano), Items: []fleetWakeItem{}, Coverage: []string{
		"Counts are retained attention causes, not wake attempts or deliveries; repeated causes may settle into one wake.",
		"Attempt and delivery counts and exact next fire are unknown: helper state/logs and connector callbacks are not a durable delivery ledger.",
		"At most 10000 newest project events and 10000 current wake locations are examined; worker filtering does not extend that suffix. Omitted counts only ranked rows within this scan.",
		"History may have been pruned. Current destination, pause, retirement and job flags do not establish eligibility at the time of an event.",
		"no_active_assigned_jobs_now means retained attention exists but no active job is currently assigned to that worker. The additional no_pending_inbox_receipts_now flag requires no retained unacknowledged inbox receipts. Neither establishes delivery, historical eligibility or work outside these sources.",
		"Local helper configuration and hosted connector subscription configuration are not included; a missing location does not rule out hosted wakes.",
	}}
	err := store.Read(ctx, scope, func(ctx context.Context, tx *sql.Tx) error {
		manager := true
		if err := store.AuthorizeProjectManager(ctx, tx, scope); err != nil {
			var denied *core.Error
			if !errors.As(err, &denied) || denied.Code != "forbidden" {
				return err
			}
			manager = false
			result.Projection = "project_read"
			result.Coverage = []string{
				"Project read shows retained job-ready causes and current worker configuration status, not inbox or destination details.",
				"Job-ready events are counted only within the bounded retained project suffix. Private event counts are not included.",
				"Scan limited is unknown unless visible wake locations exceed the limit; the private project suffix overflow is not disclosed. Omitted counts only ranked rows within this scan.",
				"Current state does not establish wake eligibility at the time of an event. Attempt and delivery counts and exact next fire remain unknown.",
			}
		}
		if worker != "" {
			var exists bool
			if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM workers WHERE project_id=? AND id=?)`, scope.ProjectID, worker).Scan(&exists); err != nil {
				return err
			}
			if !exists {
				return core.Fail("not_found", "The worker was not found in this project.", 404)
			}
		}
		// Count the same bounded suffix in the project/sequence index. Only
		// managers see the total. Readers count just the ready rows below.
		if manager {
			var n int
			if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM (
 SELECT sequence FROM events WHERE project_id=? ORDER BY sequence DESC LIMIT ?)`, scope.ProjectID, fleetWakeScanLimit+1).Scan(&n); err != nil {
				return err
			}
			result.EventsScanned = min(n, fleetWakeScanLimit)
			limited := n > fleetWakeScanLimit
			result.ScanLimited = &limited
		}
		// First traverse the indexed, raw project suffix with its original limit.
		// Mask private fields of hidden rows without reading their payloads, but
		// only filter visibility after LIMIT; a quiet worker cannot extend it.
		// Group exact bounded raw payloads (and all other event identity fields)
		// before JSON extraction: identical bytes share parsing and every
		// snapshot join, retaining multiplicity and newest sequence. Oversized
		// or non-text payloads retain separate rows, and malformed visible JSON
		// still fails on extraction. The bounded suffix runs as a co-routine
		// rather than materializing multiple 10,000-row intermediates.
		rows, err := tx.QueryContext(ctx, `WITH suffix AS NOT MATERIALIZED (
 SELECT sequence,event_type,
 CASE WHEN event_type='job.ready' OR (?3 AND event_type='message.sent') THEN resource_id END AS resource_id,
 CASE WHEN event_type='job.ready' OR (?3 AND event_type='message.sent') THEN created_at END AS created_at,
 CASE WHEN event_type='job.ready' OR (?3 AND event_type='message.sent') THEN revision END AS revision,
 CASE WHEN (event_type='job.ready' OR (?3 AND event_type='message.sent')) AND typeof(payload_json)='text' AND octet_length(payload_json)<=4096*octet_length('a') THEN payload_json END AS payload
 FROM events WHERE project_id=?1 ORDER BY sequence DESC LIMIT ?2),
 grouped_raw AS MATERIALIZED (
 SELECT max(sequence) AS sequence,event_type,resource_id,created_at,revision,payload,count(*) AS occurrences
 FROM suffix WHERE event_type='job.ready' OR (?3 AND event_type='message.sent')
 GROUP BY event_type,resource_id,created_at,revision,payload,
 CASE WHEN payload IS NULL THEN sequence ELSE 0 END),
 grouped_attention AS MATERIALIZED (
 SELECT sequence,event_type,resource_id,created_at,revision,
 json_extract(payload,'$.recipient_worker_id') AS recipient,
 json_extract(payload,'$.sender_worker_id') AS sender,occurrences FROM grouped_raw)
 SELECT e.event_type,e.resource_id,e.created_at,e.occurrences,
 coalesce(e.recipient,''),coalesce(sw.id,''),
 coalesce(w.name,''),coalesce(l.kind,''),coalesce(l.host,''),coalesce(l.target,''),coalesce(p.paused,0),r.worker_id IS NOT NULL,
 EXISTS(SELECT 1 FROM jobs active WHERE active.project_id=w.project_id AND active.worker_id=w.id AND active.status='active'),
 CASE WHEN ? THEN EXISTS(SELECT 1 FROM inbox_messages pending WHERE pending.project_id=w.project_id AND pending.recipient_worker_id=w.id AND pending.outbox_state IN (1,2)) ELSE 0 END,
 coalesce(j.status,''),coalesce(j.worker_id,''),
 coalesce(m.origin_kind,''),coalesce(a.kind,''),coalesce(a.operation_id,''),coalesce(a.evidence_id,''),coalesce(a.pull_number,0),coalesce(cf.kind,''),coalesce(cf.branch,''),coalesce(cf.pull_number,0),
 (e.event_type<>'message.sent' OR e.revision>1 OR NOT EXISTS(SELECT 1 FROM inbox_branch_notices c WHERE c.project_id=? AND c.message_id=e.resource_id AND (c.quiet=1 OR c.inactive=1)))
 FROM grouped_attention e
 LEFT JOIN workers w ON w.project_id=? AND w.id=e.recipient
 LEFT JOIN workers sw ON sw.project_id=w.project_id AND sw.id=e.sender
 LEFT JOIN worker_wake_locations l ON l.project_id=w.project_id AND l.worker_id=w.id
 LEFT JOIN worker_pause_state p ON p.project_id=w.project_id AND p.worker_id=w.id
 LEFT JOIN worker_retirements r ON r.project_id=w.project_id AND r.worker_id=w.id
 LEFT JOIN jobs j ON j.project_id=w.project_id AND j.id=e.resource_id AND e.event_type='job.ready'
 LEFT JOIN inbox_messages m ON m.project_id=w.project_id AND m.id=e.resource_id AND m.recipient_worker_id=w.id AND e.event_type='message.sent'
 LEFT JOIN inbox_attention a ON a.project_id=m.project_id AND a.message_id=m.id
 LEFT JOIN inbox_branch_notices cf ON cf.project_id=m.project_id AND cf.message_id=m.id
 ORDER BY e.sequence DESC`, scope.ProjectID, fleetWakeScanLimit, manager, manager, scope.ProjectID, scope.ProjectID)
		if err != nil {
			return err
		}
		type groupKey struct{ worker, cause, source, sourceWorker, relatedKind, related string }
		groups := map[groupKey]*fleetWakeItem{}
		hasEvents := map[string]bool{}
		for rows.Next() {
			var item fleetWakeItem
			var jobStatus, jobWorker, noticeKind, operation, evidence string
			var pull, branchPull int
			var occurrences int64
			var branchKind, branch string
			var audible, activeAssigned, pendingInbox bool
			if err := rows.Scan(&item.Cause, &item.SampleResourceID, &item.FirstAt, &occurrences, &item.WorkerID, &item.SourceWorkerID, &item.WorkerName, &item.Kind, &item.Host, &item.Target, &item.Paused, &item.Retired, &activeAssigned, &pendingInbox, &jobStatus, &jobWorker, &item.Source, &noticeKind, &operation, &evidence, &pull, &branchKind, &branch, &branchPull, &audible); err != nil {
				rows.Close()
				return err
			}
			if !manager {
				result.EventsScanned += int(occurrences)
			}
			at, err := time.Parse(time.RFC3339Nano, item.FirstAt)
			if err != nil {
				rows.Close()
				return core.Fail("storage_unavailable", "Stored event time is unavailable.", 500)
			}
			if at.Before(since) || at.After(now) || !audible || item.WorkerID == "" || item.WorkerName == "" || worker != "" && item.WorkerID != worker {
				continue
			}
			if !workermodel.ValidFleetWakeWorkerID(item.WorkerID) || !validPrimaryID(item.SampleResourceID) || item.SourceWorkerID != "" && !workermodel.ValidFleetWakeWorkerID(item.SourceWorkerID) || len(item.WorkerName) > 240 {
				rows.Close()
				return core.Fail("storage_unavailable", "Stored wake report identity is unavailable.", 500)
			}
			item.Flags = []string{}
			if !activeAssigned {
				item.Flags = append(item.Flags, "no_active_assigned_jobs_now")
				if manager && !pendingInbox {
					item.Flags = append(item.Flags, "no_pending_inbox_receipts_now")
				}
			}
			item.Configured = item.Kind != ""
			if branchKind != "" {
				noticeKind = branchKind
				pull = branchPull
				item.RelatedKind, item.RelatedID = "branch", branch
			}
			if item.Cause == "message.sent" && item.Source == "" {
				item.Source = "retained_unknown"
			}
			if item.Source == "controller" && noticeKind != "" {
				item.Source += ":" + noticeKind
			}
			switch {
			case evidence != "":
				item.RelatedKind, item.RelatedID = "evidence", evidence
			case operation != "":
				item.RelatedKind, item.RelatedID = "operation", operation
				if noticeKind == "health" {
					item.RelatedKind = "health_issue"
				}
			case pull > 0:
				item.RelatedKind, item.RelatedID = "pull", strconv.Itoa(pull)
			}
			if item.Cause == "job.ready" {
				item.Source = "job.ready"
				item.RelatedKind, item.RelatedID = "job", item.SampleResourceID
				switch jobStatus {
				case "":
					item.Flags = append(item.Flags, "job_missing_now")
				case "parked", "blocked", "completed":
					item.Flags = append(item.Flags, "job_"+jobStatus+"_now")
				}
				if jobStatus != "" && jobWorker != item.WorkerID {
					item.Flags = append(item.Flags, "job_reassigned_now")
				}
			}
			if !manager {
				item.SourceWorkerID, item.SampleResourceID = "", ""
				item.Kind, item.Host, item.Target = "", "", ""
				if jobStatus == "" {
					item.RelatedKind, item.RelatedID = "", ""
				}
			}
			key := groupKey{item.WorkerID, item.Cause, item.Source, item.SourceWorkerID, item.RelatedKind, item.RelatedID}
			if group := groups[key]; group != nil {
				group.Count += occurrences
				first, _ := time.Parse(time.RFC3339Nano, group.FirstAt)
				last, _ := time.Parse(time.RFC3339Nano, group.LastAt)
				if at.Before(first) {
					group.FirstAt = item.FirstAt
				}
				if at.After(last) {
					group.LastAt = item.FirstAt
				}
			} else {
				item.Count = occurrences
				item.LastAt = item.FirstAt
				groups[key] = &item
			}
			hasEvents[item.WorkerID] = true
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		rows.Close()
		for _, item := range groups {
			result.Items = append(result.Items, *item)
		}
		locationQuery := `SELECT w.id,w.name,l.kind,l.host,l.target,coalesce(p.paused,0),r.worker_id IS NOT NULL
 FROM worker_wake_locations l JOIN workers w ON w.project_id=l.project_id AND w.id=l.worker_id
 LEFT JOIN worker_pause_state p ON p.project_id=w.project_id AND p.worker_id=w.id
 LEFT JOIN worker_retirements r ON r.project_id=w.project_id AND r.worker_id=w.id
 WHERE l.project_id=?`
		locationArgs := []any{scope.ProjectID}
		if worker != "" {
			locationQuery += " AND l.worker_id=?"
			locationArgs = append(locationArgs, worker)
		}
		locationQuery += " ORDER BY l.worker_id LIMIT ?"
		locationArgs = append(locationArgs, fleetWakeScanLimit+1)
		rows, err = tx.QueryContext(ctx, locationQuery, locationArgs...)
		if err != nil {
			return err
		}
		defer rows.Close()
		locations := 0
		for rows.Next() {
			item := fleetWakeItem{Cause: "wake_location", Source: "wake_location", Configured: true, Flags: []string{}}
			if err := rows.Scan(&item.WorkerID, &item.WorkerName, &item.Kind, &item.Host, &item.Target, &item.Paused, &item.Retired); err != nil {
				return err
			}
			if locations == fleetWakeScanLimit {
				limited := true
				result.ScanLimited = &limited
				break
			}
			locations++
			if !workermodel.ValidFleetWakeWorkerID(item.WorkerID) {
				return core.Fail("storage_unavailable", "Stored wake report identity is unavailable.", 500)
			}
			if !manager {
				item.Kind, item.Host, item.Target = "", "", ""
			}
			if !hasEvents[item.WorkerID] {
				result.Items = append(result.Items, item)
			}
		}
		return rows.Err()
	})
	if err != nil {
		return result, err
	}
	sort.Slice(result.Items, func(i, j int) bool {
		a, b := result.Items[i], result.Items[j]
		if a.Count != b.Count {
			return a.Count > b.Count
		}
		if a.WorkerID != b.WorkerID {
			return a.WorkerID < b.WorkerID
		}
		if a.Cause != b.Cause {
			return a.Cause < b.Cause
		}
		if a.Source != b.Source {
			return a.Source < b.Source
		}
		if a.SourceWorkerID != b.SourceWorkerID {
			return a.SourceWorkerID < b.SourceWorkerID
		}
		if a.RelatedKind != b.RelatedKind {
			return a.RelatedKind < b.RelatedKind
		}
		return a.RelatedID < b.RelatedID
	})
	if len(result.Items) > limit {
		result.Omitted = len(result.Items) - limit
		result.Items = result.Items[:limit]
	}
	return result, nil
}
