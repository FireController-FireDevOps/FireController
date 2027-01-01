package instancehealth

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/apiroutes"
	"github.com/FireController-FireDevOps/FireController/internal/computers"
	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/inbox"
	"github.com/FireController-FireDevOps/FireController/internal/opvars"
	"github.com/FireController-FireDevOps/FireController/internal/settingsmodel"
)

const (
	computerQuietKind = "computer_quiet"
	// computerForget is how long a computer that is off or quiet stays listed.
	computerForget = 7 * 24 * time.Hour
	// computerLimit bounds the computers one project remembers.
	computerLimit      = 32
	computerChatsLimit = 64
)

func registerComputers(mux apiroutes.Registrar, store *core.Store) {
	project := "/api/v1/projects/{project_id}"
	apiroutes.Client(mux).HandleFunc("GET "+project+"/health/computers", listComputers(store))
	apiroutes.Private(mux).HandleFunc("POST "+project+"/wake/computer", reportComputer(store, time.Now))
}

// reportComputer takes one reading from a wake helper, acts on it and answers
// with the messages the helper should pass to its chats. A repeated reading is
// harmless, so it needs no idempotency key and leaves no receipt.
func reportComputer(store *core.Store, now func() time.Time) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		scope, err := apiroutes.Authorize(store, r)
		if err != nil {
			core.WriteError(w, err)
			return
		}
		if _, err := core.QueryKeys(r, "invalid_query"); err != nil {
			core.WriteError(w, err)
			return
		}
		var report computers.Report
		if err := core.ReadJSONLimit(w, r, &report, 32<<10); err != nil {
			core.WriteError(w, err)
			return
		}
		report.Host = strings.ToLower(report.Host)
		if !report.Valid() {
			core.WriteError(w, core.Fail("validation_failed", "Send one reading with a host, a name, memory and disk sizes, users, groups and answers.", 400))
			return
		}
		var order computers.Order
		err = store.WriteAfterRead(r.Context(), scope, func(ctx context.Context, tx *sql.Tx) error {
			order, err = applyComputerReport(ctx, tx, scope.ProjectID, now().UTC(), report)
			return err
		})
		respond(w, order, err)
	}
}

func applyComputerReport(ctx context.Context, tx *sql.Tx, project string, now time.Time, report computers.Report) (computers.Order, error) {
	var none computers.Order
	record, known, err := readComputer(ctx, tx, project, report.Host)
	if err != nil {
		return none, err
	}
	if !known {
		var count int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM computers WHERE project_id=?`, project).Scan(&count); err != nil {
			return none, err
		}
		if count >= computerLimit {
			return none, core.Fail("computer_limit", "This project already lists as many computers as it can.", 409)
		}
	}
	setting, err := opvars.ReadSetting(ctx, tx, project, settingsmodel.ComputerSteps)
	if err != nil {
		return none, err
	}
	chats, err := computerChats(ctx, tx, project, report.Host)
	if err != nil {
		return none, err
	}
	wasHeld := record.HoldUntil(now) != 0
	notices := record.Apply(now, report, setting.Value == settingsmodel.Act, chats)
	routine, err := routineUsageNotice(ctx, tx, project, now, report, &record)
	if err != nil {
		return none, err
	}
	if err := saveComputer(ctx, tx, project, report.Host, record); err != nil {
		return none, err
	}
	if wasHeld || record.HoldUntil(now) != 0 {
		if err := core.RefreshJobUsage(ctx, tx, project, "", now); err != nil {
			return none, err
		}
	}
	if err := tellComputerNotices(ctx, tx, project, report.Host, now, notices); err != nil {
		return none, err
	}
	order := computers.Order{State: record.State, Asks: record.Pending, UsageRoutine: routine}
	if order.Asks == nil {
		order.Asks = []computers.Ask{}
	}
	return order, nil
}

func readComputer(ctx context.Context, tx *sql.Tx, project, host string) (computers.Record, bool, error) {
	var record computers.Record
	var body string
	err := tx.QueryRowContext(ctx, `SELECT record_json FROM computers WHERE project_id=? AND host=?`, project, host).Scan(&body)
	if errors.Is(err, sql.ErrNoRows) {
		return record, false, nil
	}
	if err == nil {
		err = json.Unmarshal([]byte(body), &record)
	}
	return record, true, err
}

func saveComputer(ctx context.Context, tx *sql.Tx, project, host string, record computers.Record) error {
	body, err := json.Marshal(record)
	// Prioritise health and pending instructions over optional history.
	if len(body) > 128<<10 {
		record.History = nil
		record.ClaudeResets, record.CodexResets = nil, nil
		body, err = json.Marshal(record)
		if len(body) > 128<<10 {
			record.Claude, record.Codex, record.Session = nil, nil, ""
			body, err = json.Marshal(record)
		}
	}
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO computers(project_id,host,held,record_json) VALUES(?,?,?,?)
		ON CONFLICT(project_id,host) DO UPDATE SET held=excluded.held,record_json=excluded.record_json`, project, host, record.Held(), string(body))
	return err
}

// computerChats lists the chats on the host that the project's workers have
// claimed, without paused and retired workers.
func computerChats(ctx context.Context, tx *sql.Tx, project, host string) ([]computers.Chat, error) {
	rows, err := tx.QueryContext(ctx, `SELECT w.id,w.name,l.kind,l.target
		FROM worker_wake_locations l JOIN workers w ON w.project_id=l.project_id AND w.id=l.worker_id
		LEFT JOIN worker_pause_state p ON p.project_id=w.project_id AND p.worker_id=w.id
		LEFT JOIN worker_retirements r ON r.project_id=w.project_id AND r.worker_id=w.id
		WHERE l.project_id=? AND lower(l.host)=? AND l.kind IN ('codex','claude') AND coalesce(p.paused,0)=0 AND r.worker_id IS NULL
		ORDER BY w.id LIMIT ?`, project, host, computerChatsLimit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var chats []computers.Chat
	for rows.Next() {
		var chat computers.Chat
		if err := rows.Scan(&chat.WorkerID, &chat.Name, &chat.Kind, &chat.Target); err != nil {
			return nil, err
		}
		chats = append(chats, chat)
	}
	return chats, rows.Err()
}

// tellComputerNotices sends every notice, so the coordinator hears what was
// seen and done each time. Without a coordinator the operators are told.
func tellComputerNotices(ctx context.Context, tx *sql.Tx, project, host string, now time.Time, notices []computers.Notice) error {
	for i, notice := range notices {
		key := fmt.Sprintf("computer-health:%s:%s:%d:%d", project, host, now.UnixNano(), i)
		worker, body := notice.WorkerID, "FireController computer health: "+notice.Body
		if worker == "" {
			body += " The Health page and health_computers_list (CLI: fc health computers) show its latest reading and recent history."
			var err error
			if worker, err = inbox.RoleHolder(ctx, tx, project, inbox.RoleCoordinator); err != nil {
				return err
			}
			if worker == "" {
				if err := inbox.NotifyOperators(ctx, tx, servicePrincipal, key, body); err != nil {
					return err
				}
				continue
			}
		}
		if _, err := inbox.PublishControllerMessage(ctx, tx, core.Scope{ProjectID: project, PrincipalID: servicePrincipal}, key, worker, body); err != nil {
			return err
		}
	}
	return nil
}

// quietComputers finds computers whose readings stopped. The user is alerted
// too, because the coordinator may be on the computer that froze. A computer
// that another project still hears from only tells its own coordinator.
func (m *Monitor) quietComputers(ctx context.Context, tx *sql.Tx, now time.Time) (finding, error) {
	f := finding{kind: computerQuietKind, ok: true}
	rows, err := tx.QueryContext(ctx, `SELECT c.project_id,c.host,c.record_json FROM computers c WHERE NOT EXISTS(SELECT 1 FROM project_archives a WHERE a.project_id=c.project_id) ORDER BY c.host,c.project_id LIMIT 1000`)
	if err != nil {
		return f, err
	}
	type row struct {
		project, host string
		record        computers.Record
	}
	var all []row
	for rows.Next() {
		var r row
		var body string
		if err = rows.Scan(&r.project, &r.host, &body); err == nil {
			err = json.Unmarshal([]byte(body), &r.record)
		}
		if err != nil {
			rows.Close()
			return f, err
		}
		all = append(all, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return f, err
	}
	// Recheck current claims before deciding which jobs are due. A worker
	// can move between machines without either helper reporting a change.
	refreshed := map[string]bool{}
	for _, r := range all {
		if r.record.HoldUntil(now) != 0 && !refreshed[r.project] {
			if err := core.RefreshJobUsage(ctx, tx, r.project, "", now); err != nil {
				return f, err
			}
			refreshed[r.project] = true
		}
	}
	heard, reported := map[string]bool{}, map[string]bool{}
	for i := range all {
		r := &all[i]
		if (r.record.State == computers.Quiet || r.record.State == computers.Off) && now.Sub(r.record.Seen) > computerForget {
			if _, err := tx.ExecContext(ctx, `DELETE FROM computers WHERE project_id=? AND host=?`, r.project, r.host); err != nil {
				return f, err
			}
			r.host = ""
			continue
		}
		// Nothing can arrive while FireController itself is down.
		last := r.record.Seen
		if m.started.After(last) {
			last = m.started
		}
		if r.record.State != computers.Quiet && r.record.State != computers.Off && now.Sub(last) >= computers.QuietAfter {
			notice := r.record.GoQuiet(now)
			if err := saveComputer(ctx, tx, r.project, r.host, r.record); err != nil {
				return f, err
			}
			if err := tellComputerNotices(ctx, tx, r.project, r.host, now, []computers.Notice{notice}); err != nil {
				return f, err
			}
		}
		if r.record.State != computers.Quiet {
			heard[r.host] = true
		}
	}
	for _, r := range all {
		if r.host == "" || heard[r.host] || reported[r.host] {
			continue
		}
		reported[r.host] = true
		f.problems = append(f.problems, observation{kind: computerQuietKind, subject: short(r.host, 160), severity: "critical", detail: fmt.Sprintf(
			"%s stopped sending readings at %s UTC. It may be frozen, switched off or offline, and agent chats there may not answer. This clears when readings return.", r.record.Reading.Name, r.record.Seen.UTC().Format("2 Jan 15:04"))})
	}
	return f, nil
}

func listComputers(store *core.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		scope, err := apiroutes.Authorize(store, r)
		if err != nil {
			core.WriteError(w, err)
			return
		}
		if _, err := core.QueryKeys(r, "invalid_query"); err != nil {
			core.WriteError(w, err)
			return
		}
		result := computers.List{ProjectID: scope.ProjectID, Items: []computers.Computer{}}
		err = store.Read(r.Context(), scope, func(ctx context.Context, tx *sql.Tx) error {
			result.Items = result.Items[:0]
			rows, err := tx.QueryContext(ctx, `SELECT host,record_json FROM computers WHERE project_id=? ORDER BY host LIMIT ?`, scope.ProjectID, computerLimit)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				var host, body string
				var record computers.Record
				if err := rows.Scan(&host, &body); err != nil {
					return err
				}
				if err := json.Unmarshal([]byte(body), &record); err != nil {
					return err
				}
				view := record.View(host)
				view.HoldUntil = record.HoldUntil(time.Now())
				result.Items = append(result.Items, view)
			}
			if err := rows.Err(); err != nil {
				return err
			}
			for i := range result.Items {
				item := &result.Items[i]
				if item.HoldUntil != 0 {
					item.WaitingWorkers, err = core.CodexWorkers(ctx, tx, scope.ProjectID, item.Host)
					if err != nil {
						return err
					}
				}
			}
			return nil
		})
		respond(w, result, err)
	}
}
