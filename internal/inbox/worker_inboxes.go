package inbox

import (
	"cmp"
	"context"
	"database/sql"
	"net/http"
	"slices"
	"strings"

	"github.com/FireController-FireDevOps/FireController/internal/apiroutes"
	"github.com/FireController-FireDevOps/FireController/internal/core"
)

// What still waits for its recipient. The pending inbox and the counts beside
// every worker both use these two, so they can't disagree. currentNotice needs
// latestForwardingJoin. Retirement also forwards the notices it leaves out.
const (
	waitingDelivery = `(` + deliveryPending + ` OR m.outbox_state=0)`
	// currentNotice leaves out FireController's notices that something newer
	// replaced, unless they were forwarded.
	currentNotice = `((m.origin_kind='worker' OR f.sequence IS NOT NULL OR NOT EXISTS (
 SELECT 1 FROM inbox_attention a WHERE a.project_id=m.project_id AND a.message_id=m.id AND a.inactive=1))
 AND (f.sequence IS NOT NULL OR NOT EXISTS (
 SELECT 1 FROM inbox_branch_notices c WHERE c.project_id=m.project_id AND c.message_id=m.id AND c.inactive=1)))`
)

// inboxSelection narrows a worker's inbox to one kind of sender or message, or to
// what the worker has dealt with.
type inboxSelection struct {
	from    string
	kind    string
	handled bool
}

type inboxSelectionKey struct{}

func inboxSelectionFrom(ctx context.Context) inboxSelection {
	selection, _ := ctx.Value(inboxSelectionKey{}).(inboxSelection)
	return selection
}

func (s inboxSelection) sql() string {
	var query string
	switch s.from {
	case "workers":
		query = " AND m.origin_kind='worker'"
	case "controller":
		query = " AND m.origin_kind='controller'"
	}
	switch s.kind {
	case "question":
		query += " AND m.kind='question'"
	case "report":
		query += " AND m.kind='report'"
	}
	if s.handled {
		query += " AND NOT (" + waitingDelivery + " AND " + currentNotice + ")"
	}
	return query
}

// selectInbox reads `from`, `kind` and `handled`, and binds the page cursor to them.
func selectInbox(r *http.Request, filter string) (*http.Request, string, error) {
	handled, err := boolFilter(r, "handled")
	if err != nil {
		return r, "", err
	}
	selection := inboxSelection{from: r.URL.Query().Get("from"), kind: r.URL.Query().Get("kind"), handled: handled}
	if selection.from != "" && selection.from != "workers" && selection.from != "controller" {
		return r, "", core.Fail("validation_failed", "from is workers or controller.", http.StatusBadRequest)
	}
	if selection.kind != "" && selection.kind != "question" && selection.kind != "report" {
		return r, "", core.Fail("validation_failed", "kind is question or report.", http.StatusBadRequest)
	}
	if selection.from != "" {
		filter += ":from=" + selection.from
	}
	if selection.kind != "" {
		filter += ":kind=" + selection.kind
	}
	if handled {
		filter += ":handled=true"
	}
	return r.WithContext(context.WithValue(r.Context(), inboxSelectionKey{}, selection)), filter, nil
}

type workerInbox struct {
	WorkerID string `json:"worker_id"`
	Name     string `json:"name"`
	// Roles are the project roles the worker holds.
	Roles   []string `json:"roles"`
	Retired bool     `json:"retired,omitempty"`
	// Questions and Messages wait for the worker, from agents and people. Notices
	// are FireController's own.
	Questions int `json:"questions"`
	Messages  int `json:"messages"`
	Notices   int `json:"notices"`
	// WaitingSince is when the oldest open question came, or else the oldest message.
	WaitingSince string `json:"waiting_since,omitempty"`
	ActiveJobs   int    `json:"active_jobs"`
	// JobsMovedAt is when an active job last changed.
	JobsMovedAt string `json:"jobs_moved_at,omitempty"`
	oldest      int64
}

type workerInboxes struct {
	ProjectID string `json:"project_id"`
	// PeopleID sends the messages people write on the website.
	PeopleID string        `json:"people_id"`
	Items    []workerInbox `json:"items"`
}

func (h *handler) workerInboxes(w http.ResponseWriter, r *http.Request) {
	scope, err := apiroutes.Authorize(h.store, r)
	if err != nil {
		core.WriteError(w, err)
		return
	}
	if _, err := core.QueryKeys(r, "validation_failed"); err != nil {
		core.WriteError(w, err)
		return
	}
	var out workerInboxes
	err = h.store.Read(r.Context(), scope, func(ctx context.Context, tx *sql.Tx) error {
		var err error
		out, err = readWorkerInboxes(ctx, tx, scope.ProjectID)
		return err
	})
	if err != nil {
		core.WriteError(w, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, out)
}

// readWorkerInboxes lists every worker with what waits for it. The order is who
// needs a look first: open questions by the longest wait, then messages by the
// longest wait, then by name. Notices don't move a worker up.
func readWorkerInboxes(ctx context.Context, tx *sql.Tx, project string) (workerInboxes, error) {
	out := workerInboxes{ProjectID: project, PeopleID: pageMailbox(project), Items: []workerInbox{}}
	rows, err := tx.QueryContext(ctx, `SELECT w.id,w.name,EXISTS(SELECT 1 FROM worker_retirements r WHERE r.project_id=w.project_id AND r.worker_id=w.id),
 coalesce((SELECT group_concat(role,' ') FROM (SELECT role FROM project_roles r WHERE r.project_id=w.project_id AND r.worker_id=w.id ORDER BY role)),''),
 (SELECT count(*) FROM jobs j WHERE j.project_id=w.project_id AND j.worker_id=w.id AND j.status='active'),
 coalesce((SELECT max(j.updated_at) FROM jobs j WHERE j.project_id=w.project_id AND j.worker_id=w.id AND j.status='active'),'')
 FROM workers w WHERE w.project_id=? AND w.id<>?`, project, out.PeopleID)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	at := map[string]int{}
	for rows.Next() {
		var item workerInbox
		var roles string
		if err := rows.Scan(&item.WorkerID, &item.Name, &item.Retired, &roles, &item.ActiveJobs, &item.JobsMovedAt); err != nil {
			return out, err
		}
		if item.Retired {
			roles = "" // A retired holder leaves the role vacant.
		}
		item.Roles = strings.Fields(roles)
		at[item.WorkerID] = len(out.Items)
		out.Items = append(out.Items, item)
	}
	if err := rows.Err(); err != nil {
		return out, err
	}
	waiting, err := tx.QueryContext(ctx, `SELECT m.recipient_worker_id,m.origin_kind,m.question_state='open',m.sequence,m.created_at
 FROM inbox_messages m INDEXED BY inbox_wake_pending`+latestForwardingJoin+` WHERE m.project_id=? AND `+deliveryPending+` AND `+currentNotice+` ORDER BY m.sequence`, project)
	if err != nil {
		return out, err
	}
	defer waiting.Close()
	for waiting.Next() {
		var worker, origin, created string
		var question bool
		var sequence int64
		if err := waiting.Scan(&worker, &origin, &question, &sequence, &created); err != nil {
			return out, err
		}
		index, ok := at[worker]
		if !ok {
			continue
		}
		item := &out.Items[index]
		switch {
		case origin == "controller":
			item.Notices++
		case question:
			if item.Questions == 0 {
				item.oldest, item.WaitingSince = sequence, created
			}
			item.Questions++
		default:
			if item.Questions+item.Messages == 0 {
				item.oldest, item.WaitingSince = sequence, created
			}
			item.Messages++
		}
	}
	slices.SortFunc(out.Items, func(a, b workerInbox) int {
		return cmp.Or(cmp.Compare(a.rank(), b.rank()), cmp.Compare(a.oldest, b.oldest),
			strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)), strings.Compare(a.WorkerID, b.WorkerID))
	})
	return out, waiting.Err()
}

func (w workerInbox) rank() int {
	switch {
	case w.Questions > 0:
		return 0
	case w.Messages > 0:
		return 1
	case !w.Retired:
		return 2
	}
	return 3
}
