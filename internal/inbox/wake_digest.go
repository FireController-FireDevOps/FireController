package inbox

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/apiroutes"
	"github.com/FireController-FireDevOps/FireController/internal/core"
)

const wakeInboxJoin = ` FROM inbox_messages m INDEXED BY inbox_recipient_pending
 LEFT JOIN inbox_attention a ON a.project_id=m.project_id AND a.message_id=m.id
 LEFT JOIN inbox_branch_notices c ON c.project_id=m.project_id AND c.message_id=m.id`

var wakePendingRows = ` WHERE m.project_id=? AND m.recipient_worker_id=? AND ` + deliveryPending

// Forwarding returns a delivery to the active inbox even when the original
// Controller attention has been superseded. Match the pending inbox view.
const wakeForwarded = `EXISTS (
 SELECT 1 FROM events WHERE project_id=m.project_id AND resource_id=m.id AND ` + forwardingEvent + `)`

const wakeActive = `((coalesce(a.inactive,0)=0 AND coalesce(c.inactive,0)=0) OR ` + wakeForwarded + `)`

// An unread job notice remains readable. If a hold interrupted its reminder
// clock, let the job's next scheduled delivery re-enable inbox wakes. Using
// wall time here would trigger a backlog wake as soon as usage returns.
const wakeAudible = ` AND (coalesce(c.quiet,0)=0 OR ` + wakeForwarded + `)
 AND (coalesce(a.kind,'')<>'health' OR NOT EXISTS(
 SELECT 1 FROM instance_health_issues i JOIN job_usage_holds h ON h.project_id=i.project_id
 AND h.job_id=substr(i.subject,length(i.project_id)+2)
 WHERE i.id=a.operation_id AND i.project_id=m.project_id AND i.kind IN ('job_quiet','job_blocked')
 AND h.until_unix>h.started_unix AND h.until_unix>unixepoch(substr(max(i.notified_at,i.last_reminder_at),1,19))))`

const wakeDigestRepeatLimit = 3

type WakeDigestEntry struct {
	CreatedAt time.Time `json:"created_at"`
	Sender    string    `json:"sender"`
	Preview   string    `json:"preview"`
	Notices   int       `json:"notices,omitempty"`
}

// wakeBranchesHeader asks for the digest's branches line. Older wake helpers
// refuse fields they don't know and would hold the wake.
const wakeBranchesHeader = "X-FC-Wake-Branches"

type WakeDigest struct {
	OpenQuestions int               `json:"open_questions,omitempty"`
	Pending       int               `json:"pending"`
	OverHour      int               `json:"over_hour"`
	Oldest        *WakeDigestEntry  `json:"oldest,omitempty"`
	Repeated      []WakeDigestEntry `json:"repeated,omitempty"`
	Branches      string            `json:"branches,omitempty"`
	// The project's reminder cadence, so host helpers remind on the same
	// schedule as the server.
	ReminderFirstSeconds int `json:"reminder_first_seconds,omitempty"`
	ReminderEverySeconds int `json:"reminder_every_seconds,omitempty"`
}

// SummaryLine is the first digest line shown by the wake helper and inbox list.
func (d WakeDigest) SummaryLine(now time.Time) string {
	line := fmt.Sprintf("%d pending, %d over 1h", d.Pending, d.OverHour)
	if d.OpenQuestions == 1 {
		line += ", 1 open question"
	} else if d.OpenQuestions > 1 {
		line += fmt.Sprintf(", %d open questions", d.OpenQuestions)
	}
	if d.Oldest != nil {
		age := max(now.Sub(d.Oldest.CreatedAt), 0)
		if age >= time.Hour {
			line += fmt.Sprintf(", oldest %dh", age/time.Hour)
		} else {
			line += fmt.Sprintf(", oldest %dm", age/time.Minute)
		}
		line += " from " + d.Oldest.PreviewLine()
	}
	if d.Branches != "" {
		line += " · " + d.Branches
	}
	if d.OpenQuestions != 0 {
		line += " · Reply or close as obsolete with a reason."
	}
	return line
}

// PreviewLine quotes the excerpt and includes a count for repeated notices.
func (e WakeDigestEntry) PreviewLine() string {
	sender := strings.Join(strings.Fields(e.Sender), " ")
	if e.Notices > 1 {
		sender += fmt.Sprintf(" (%d notices)", e.Notices)
	}
	return fmt.Sprintf("%s: %q", sender, e.Preview)
}

// OldestHostWakeSQL selects the oldest audible delivery for host claim h.
// Imported messages may use offsets or decimal commas in their timestamps.
var OldestHostWakeSQL = `coalesce((SELECT m.created_at` + wakeInboxJoin + `
 WHERE m.project_id=h.project_id AND m.recipient_worker_id=h.worker_id AND ` + deliveryPending + ` AND ` + wakeActive + wakeAudible + `
 ORDER BY julianday(replace(m.created_at,',','.')),m.sequence LIMIT 1),'')`

type WakeSummary struct {
	Pending, OverHour, OpenQuestions int
	Oldest                           time.Time
}

// ReadConnectorWakeSummary keeps connector webhooks body-free and excludes
// messages the worker sent itself, matching connector attention events.
func ReadConnectorWakeSummary(ctx context.Context, q queryer, project, worker string, now time.Time) (WakeSummary, error) {
	rows, err := q.QueryContext(ctx, `SELECT m.created_at,m.question_state`+wakeInboxJoin+wakePendingRows+` AND `+wakeActive+wakeAudible+`
 AND m.sender_worker_id IS NOT ?`, project, worker, worker)
	if err != nil {
		return WakeSummary{}, err
	}
	defer rows.Close()
	var summary WakeSummary
	cutoff := now.Add(-WakeFirstReminder)
	for rows.Next() {
		var raw string
		var questionState string
		if err := rows.Scan(&raw, &questionState); err != nil {
			return WakeSummary{}, err
		}
		at, err := time.Parse(time.RFC3339Nano, raw)
		if err != nil {
			return WakeSummary{}, core.Fail("storage_unavailable", "Stored inbox timestamp is unavailable.", 500)
		}
		summary.Pending++
		if questionState == questionOpen {
			summary.OpenQuestions++
		}
		if !at.After(cutoff) {
			summary.OverHour++
		}
		if summary.Oldest.IsZero() || at.Before(summary.Oldest) {
			summary.Oldest = at
		}
	}
	return summary, rows.Err()
}

func (h *handler) wakeDigest(w http.ResponseWriter, r *http.Request) {
	scope, err := apiroutes.Authorize(h.store, r)
	if err != nil {
		core.WriteError(w, err)
		return
	}
	if _, err = core.QueryKeys(r, "invalid_query"); err != nil {
		core.WriteError(w, err)
		return
	}
	worker := r.PathValue("worker_id")
	// Keep the established project read boundary for inbox routes.
	var exists int
	if err := h.store.DB().QueryRowContext(r.Context(), `SELECT 1 FROM workers WHERE project_id=? AND id=?`, scope.ProjectID, worker).Scan(&exists); err != nil {
		core.WriteError(w, missing(err))
		return
	}
	digest, err := ReadWakeDigest(r.Context(), h.store.DB(), scope.ProjectID, worker, time.Now(), true)
	if err != nil {
		core.WriteError(w, err)
		return
	}
	if r.Header.Get(wakeBranchesHeader) != "1" {
		digest.Branches = ""
	}
	core.WriteJSON(w, http.StatusOK, digest)
}

type wakeNoticeSubject struct {
	kind, lane, subject string
	pull                int64
}

type wakeNoticeGroup struct {
	count  int
	latest WakeDigestEntry
}

// ReadWakeDigest reads the current pending projection in one database snapshot.
func ReadWakeDigest(ctx context.Context, q queryer, project, worker string, now time.Time, audible bool) (WakeDigest, error) {
	query := `SELECT m.created_at,coalesce(w.name,m.sender_worker_id,'Controller'),m.body,m.origin_kind,m.question_state,
 coalesce(a.kind,''),coalesce(a.lane,''),coalesce(a.pull_number,0),coalesce(a.operation_id,''),
 coalesce(c.kind,''),coalesce(c.branch,''),coalesce(c.pull_number,0),coalesce(c.checks,''),` + wakeActive +
		wakeInboxJoin + ` LEFT JOIN workers w ON w.project_id=m.project_id AND w.id=m.sender_worker_id` + wakePendingRows
	if audible {
		query += wakeAudible
	}
	rows, err := q.QueryContext(ctx, query+` ORDER BY m.sequence`, project, worker)
	if err != nil {
		return WakeDigest{}, err
	}
	defer rows.Close()
	var digest WakeDigest
	var oldestSubject wakeNoticeSubject
	groups := map[wakeNoticeSubject]wakeNoticeGroup{}
	branches := branchDigest{}
	for rows.Next() {
		var entry WakeDigestEntry
		var created, body, origin, operation, questionState string
		var active bool
		var subject wakeNoticeSubject
		var kind, branch, checks string
		var pull int64
		if err := rows.Scan(&created, &entry.Sender, &body, &origin, &questionState, &subject.kind, &subject.lane, &subject.pull, &operation, &kind, &branch, &pull, &checks, &active); err != nil {
			return WakeDigest{}, err
		}
		entry.CreatedAt, err = time.Parse(time.RFC3339Nano, created)
		if err != nil {
			return WakeDigest{}, core.Fail("storage_unavailable", "Stored inbox timestamp is unavailable.", 500)
		}
		if origin == "controller" && kind == "" {
			switch subject.kind {
			case "":
				subject.kind, subject.subject = "message", body
			case AttentionHealth:
				subject.subject = operation
			}
			group := groups[subject]
			group.count++
			if active {
				entry.Preview = wakePreview(body)
				group.latest = entry
			}
			groups[subject] = group
		}
		if !active {
			continue
		}
		branches.add(kind, branch, checks, pull)
		digest.Pending++
		if questionState == questionOpen {
			digest.OpenQuestions++
		}
		if !entry.CreatedAt.After(now.Add(-WakeFirstReminder)) {
			digest.OverHour++
		}
		if digest.Oldest == nil || entry.CreatedAt.Before(digest.Oldest.CreatedAt) {
			entry.Preview = wakePreview(body)
			digest.Oldest, oldestSubject = &entry, subject
		}
	}
	if err := rows.Err(); err != nil {
		return WakeDigest{}, err
	}
	for subject, group := range groups {
		if group.count < 2 || group.latest.CreatedAt.IsZero() {
			continue
		}
		if subject == oldestSubject {
			digest.Oldest.Notices = group.count
			continue
		}
		group.latest.Notices = group.count
		digest.Repeated = append(digest.Repeated, group.latest)
	}
	slices.SortFunc(digest.Repeated, func(a, b WakeDigestEntry) int {
		if order := a.CreatedAt.Compare(b.CreatedAt); order != 0 {
			return order
		}
		return strings.Compare(a.Preview, b.Preview)
	})
	digest.Repeated = digest.Repeated[:min(wakeDigestRepeatLimit, len(digest.Repeated))]
	digest.Branches = branches.line()
	first, every := WakeFirstReminder, WakeReminderEvery
	switch source := q.(type) {
	case *sql.Tx:
		first, every = ReminderCadence(ctx, source, project)
	case *sql.DB:
		first, every = ReminderCadenceDB(ctx, source, project)
	}
	digest.ReminderFirstSeconds, digest.ReminderEverySeconds = int(first/time.Second), int(every/time.Second)
	return digest, nil
}

func wakePreview(body string) string {
	body, _ = preview(body)
	return strings.Join(strings.Fields(body), " ")
}
