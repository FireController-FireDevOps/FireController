package instancehealth

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/apiroutes"
	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/healthidentity"
)

var issueIDPattern = regexp.MustCompile(`^health_issue_[0-9a-f]{32}$`)

const maxOperators = 16

// IssueList is the list response; home tells a browser whether to show the banner.
type IssueList struct {
	Visible                 bool        `json:"visible"`
	OperationsHomeProjectID string      `json:"operations_home_project_id,omitempty"`
	OpenCount               int64       `json:"open_count"`
	OpenCriticalCount       int64       `json:"open_critical_count"`
	OperatorsConfigured     bool        `json:"operators_configured"`
	Issues                  []Issue     `json:"issues"`
	StuckWork               []StuckWork `json:"stuck_work,omitempty"`
}

type Operator struct {
	ProjectID string `json:"project_id"`
	WorkerID  string `json:"worker_id"`
}

type Settings struct {
	OperationsHomeProjectID string     `json:"operations_home_project_id"`
	Operators               []Operator `json:"operators"`
	PushConfigured          bool       `json:"push_configured"`
	UpdatedAt               string     `json:"updated_at,omitempty"`
}

type settingsRequest struct {
	OperationsHomeProjectID string   `json:"operations_home_project_id"`
	Operators               []string `json:"operators"`
}

type resolveRequest struct {
	Note string `json:"note"`
}

// Register mounts project-bound routes. Reads and resolves are for instance
// administrators and, in the operations home project, its operator workers
// and project managers. Settings writes need an instance administrator.
func Register(mux apiroutes.Registrar, store *core.Store, monitor *Monitor) {
	base := "/api/v1/projects/{project_id}/health"
	apiroutes.Client(mux).HandleFunc("GET "+base+"/issues", listIssues(store))
	apiroutes.Client(mux).HandleFunc("GET "+base+"/issues/{issue_id}", readIssue(store))
	apiroutes.Client(mux).HandleFunc("POST "+base+"/issues/{issue_id}/resolve", resolveIssue(store))
	apiroutes.Client(mux).HandleFunc("GET "+base+"/settings", readSettings(store, monitor))
	apiroutes.Client(mux).HandleFunc("PUT "+base+"/settings", writeSettings(store, monitor))
	apiroutes.Private(mux).HandleFunc("POST "+base+"/test-push", testPush(store, monitor))
	apiroutes.Client(mux).HandleFunc("PUT /api/v1/projects/{project_id}/workers/{worker_id}/health-issues/{kind}", reportIssue(store))
}

// ReportedKinds are the problems an outside reporter may open for a worker.
// controller_fault is how any project's agent tells the instance operators
// that FireController itself misbehaved (a wrong result, a refused recovery
// that should work, an internal error), without knowing who runs it.
var ReportedKinds = map[string]bool{"wake_failed": true, "wake_stuck": true, "controller_fault": true}

// referencePattern is one FireController entity ID; a controller_fault with a
// reference is its own issue, so different faults are not merged.
var referencePattern = regexp.MustCompile(`^[a-z]+(_[a-z]+)*_[0-9a-f]{32}$`)

type reportRequest struct {
	State     string `json:"state"`
	Detail    string `json:"detail"`
	Reference string `json:"reference,omitempty"`
}

// ReportResult is the reported issue, or only the outcome when nothing is open.
type ReportResult struct {
	Outcome  string `json:"outcome"`
	Issue    *Issue `json:"issue,omitempty"`
	Identity string `json:"report_identity,omitempty"`
}

const bootstrapCredentialPrefix = "fc_admin_"

// Explicit credential fields are scrubbed even when their values are short or
// look like diagnostic codes. Delimiters keep the neighboring diagnosis intact.
// In quoted fields, a backslash and the following character are one unit.
// Embedded newlines belong to the same field until its closing quote. A clipped
// quoted value consumes the remaining input, including an incomplete escape.
const quotedCredentialValue = `(?:"(?:[^"\\]|\\[\s\S])*(?:"|\\?$)|'(?:[^'\\]|\\[\s\S])*(?:'|\\?$))`
const credentialFieldValue = `(?:` + quotedCredentialValue + `|[^\s,;\]})"']+)`

const authorizationFieldPrefix = `\b(?:Proxy-)?Authorization\b["']?[ \t]*[:=][ \t]*["']?`

// Keep Basic and Bearer handling intact. For other explicit schemes redact
// a single credential field on the same line, not neighboring diagnostics.
const sameLineAuthorizationValue = `(?:"(?:[^"\\\r\n]|\\[^\r\n])*(?:"|\\?\r?$)|'(?:[^'\\\r\n]|\\[^\r\n])*(?:'|\\?\r?$)|[^\s,;\]})"']+)`

var authorizationField = regexp.MustCompile(`(?i)(?:(` + authorizationFieldPrefix +
	`(?:Basic|Bearer)[ \t]+)` + credentialFieldValue + `|(` + authorizationFieldPrefix +
	`[a-z][a-z0-9_.+-]*[ \t]+)` + `(?m:` + sameLineAuthorizationValue + `))`)

const credentialFieldPrefix = `(?i)(\b(?:token|auth[_-]?token|access[_-]token|refresh[_-]token|id[_-]token|api[_-]key|x-api-key|password|client[ _-]secret)\b["']?[ \t]*[:=]`

// Across a line break, only an explicit opening quote identifies a value.
// Leave unrelated bare text on the next line alone.
var credentialField = regexp.MustCompile(`(?:` + credentialFieldPrefix + `[ \t]*[\r\n][ \t\r\n]*)` +
	quotedCredentialValue + `|` + credentialFieldPrefix + `[ \t]*)` + credentialFieldValue + `)`)

var secretLike = regexp.MustCompile(`(?i)(?:[a-z][a-z0-9+.-]*://|\bmailto:)\S+|[A-Za-z0-9_\-]{24,}`)

// diagnosticCodeLike preserves ordinary letters-only snake_case diagnostic
// words. Free text does not exempt opaque identifiers or digest-shaped data.
var diagnosticCodeLike = regexp.MustCompile(`^[a-z]+(_[a-z]+)+$`)

// Recognize rooted paths at text boundaries, not slashes within labels.
const localPathRoot = `(?:/|~/|[A-Za-z]:[/\\]|\\\\)`

var angleLocalPathLike = regexp.MustCompile(`<` + localPathRoot + `[^<>\r\n]*>`)

var localPathLike = regexp.MustCompile(
	`(^|[\s([={,:])(?:"` + localPathRoot + `[^"\r\n]*"|'` + localPathRoot + `[^'\r\n]*'|['"]?` + localPathRoot + `[^\s'"]+)`,
)

// redact bounds reported text and drops URLs, local paths and token-like strings.
func redact(value string) string {
	value = authorizationField.ReplaceAllString(value, "${1}${2}[redacted]")
	value = credentialField.ReplaceAllString(value, "${1}${2}[redacted]")
	value = secretLike.ReplaceAllStringFunc(value, func(match string) string {
		if diagnosticCodeLike.MatchString(match) {
			return match
		}
		return "[redacted]"
	})
	value = angleLocalPathLike.ReplaceAllString(value, "<[redacted]>")
	return short(localPathLike.ReplaceAllString(value, "${1}[redacted]"), 300)
}

// reportIssue lets a project write credential open or resolve one worker's
// wake problem. It maps onto the single open (kind, project/worker) issue, so
// a repeated open only bumps it and never sends a second notice.
func reportIssue(store *core.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		kind, worker := r.PathValue("kind"), r.PathValue("worker_id")
		var body reportRequest
		if err := core.ReadJSONLimit(w, r, &body, 16<<10); err != nil {
			core.WriteError(w, err)
			return
		}
		if !ReportedKinds[kind] || core.ValidateRetainedWorkerID(worker) != nil || body.State != "open" && body.State != "resolved" || len(body.Detail) > 2000 || body.Reference != "" && (kind != "controller_fault" || (!referencePattern.MatchString(body.Reference) || strings.HasPrefix(body.Reference, bootstrapCredentialPrefix))) {
			core.WriteError(w, core.Fail("validation_failed", "Report kind wake_failed, wake_stuck or controller_fault for a worker identity with state open or resolved and a short detail; only controller_fault takes a reference, one FireController ID.", 400))
			return
		}
		key, err := core.IdempotencyKey(r, "idempotency_key_required")
		if err != nil {
			core.WriteError(w, err)
			return
		}
		scope, err := apiroutes.Authorize(store, r)
		if err != nil {
			core.WriteError(w, err)
			return
		}
		subject := scope.ProjectID + "/" + url.PathEscape(worker)
		if body.Reference != "" {
			subject += "/" + body.Reference
		}
		subject = short(subject, 160)
		partition, identity := healthidentity.Report(scope.ProjectID, worker, kind, body.Reference)
		raw, err := store.Mutate(r.Context(), scope, core.Mutation{Operation: "instance.health.report", Target: worker + ":" + kind, Key: key, Request: body, Authorize: func(ctx context.Context, tx *sql.Tx) error {
			if worker == scope.WorkerID {
				return nil
			}
			bound, err := core.IsBoundConnectorWorker(ctx, tx, scope)
			if err != nil {
				return err
			}
			if bound {
				return core.Fail("forbidden", "The credential does not grant this worker operation.", 403)
			}
			return nil
		}}, func(ctx context.Context, tx *sql.Tx) (any, error) {
			if err := core.CheckWorker(ctx, tx, scope.ProjectID, worker); err != nil {
				return nil, err
			}
			now := time.Now().UTC()
			if body.State == "open" {
				if kind == "controller_fault" {
					if err := checkFaultReportBudget(ctx, tx, partition, identity, now); err != nil {
						return nil, err
					}
				}
				detail := redact(body.Detail)
				if detail == "" && kind == "controller_fault" {
					detail = "Reported without detail."
				} else if detail == "" {
					detail = "Reported by the worker wake helper."
				}
				ops, err := readOperators(ctx, tx)
				if err != nil {
					return nil, err
				}
				if err = observeReported(ctx, tx, ops, now, observation{kind: kind, subject: subject, reportIdentity: identity, severity: "warning", escalate: reportEscalate, detail: detail, repeat: true}); err != nil {
					return nil, err
				}
			} else {
				issue, err := scanIssue(tx.QueryRowContext(ctx, `SELECT `+issueColumns+` FROM instance_health_issues WHERE kind=? AND report_identity=? AND state='open'`, kind, identity))
				if errors.Is(err, sql.ErrNoRows) {
					return ReportResult{Outcome: "unchanged"}, nil
				}
				if err != nil {
					return nil, err
				}
				if err = resolve(ctx, tx, issue, stamp(now), "reported resolved"); err != nil {
					return nil, err
				}
				resolved, err := scanIssue(tx.QueryRowContext(ctx, `SELECT `+issueColumns+` FROM instance_health_issues WHERE id=?`, issue.ID))
				if err != nil {
					return nil, err
				}
				return ReportResult{Outcome: body.State, Issue: &resolved, Identity: identity}, nil
			}
			issue, err := scanIssue(tx.QueryRowContext(ctx, `SELECT `+issueColumns+` FROM instance_health_issues WHERE kind=? AND report_identity=? AND state='open'`, kind, identity))
			if err != nil {
				return nil, err
			}
			return ReportResult{Outcome: body.State, Issue: &issue, Identity: identity}, nil
		})
		if err == nil {
			var receipt ReportResult
			if json.Unmarshal(raw, &receipt) != nil ||
				!(receipt.Outcome == "unchanged" && body.State == "resolved" && receipt.Issue == nil ||
					receipt.Outcome == body.State && receipt.Issue != nil && receipt.Identity == identity && receipt.Issue.Kind == kind && receipt.Issue.State == body.State) {
				err = core.Fail("health_report_receipt_expired", "The retained health report receipt has no provable owner. This request was not run again.", http.StatusConflict)
			}
		}
		respond(w, json.RawMessage(raw), err)
	}
}

func respond(w http.ResponseWriter, value any, err error) {
	if err != nil {
		core.WriteError(w, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, value)
}

func forbidden() error {
	return core.Fail("forbidden", "Instance health is visible to instance administrators and, in the operations home project, to its operator workers and project managers.", 403)
}

func adminRequired() error {
	return core.Fail("instance_admin_required", "Changing instance health settings requires an instance administrator.", 403)
}

// visible checks the caller inside its authorized snapshot: an instance
// administrator from any project, or in the operations home project a
// configured operator worker or a project manager.
func visible(ctx context.Context, store *core.Store, tx *sql.Tx, scope core.Scope, readProjection bool) (string, error) {
	var home string
	err := tx.QueryRowContext(ctx, `SELECT operations_home_project_id FROM instance_health_settings WHERE id=1`).Scan(&home)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	if home != "" && home == scope.ProjectID {
		bound, err := core.IsBoundConnectorWorker(ctx, tx, scope)
		if err != nil {
			return "", err
		}
		if bound {
			var operator bool
			if err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM instance_operators WHERE project_id=? AND worker_id=?)`, home, scope.WorkerID).Scan(&operator); err != nil {
				return "", err
			}
			if operator {
				return home, nil
			}
		}
		err = store.RequireScopedProjectManagementTx(ctx, tx, scope, readProjection)
		if err == nil {
			return home, nil
		}
		var failure *core.Error
		if !errors.As(err, &failure) || failure.Code != "forbidden" {
			return "", err
		}
	}
	if scope.BrowserSession() {
		return "", forbidden()
	}
	admin, err := core.IsInstanceAdministrator(ctx, tx, scope)
	if err != nil {
		return "", err
	}
	if !admin {
		return "", forbidden()
	}
	return home, nil
}

func hasDeliverableOperator(ctx context.Context, tx *sql.Tx, home string) (bool, error) {
	rows, err := tx.QueryContext(ctx, `SELECT o.worker_id FROM instance_operators o
 JOIN workers w ON w.project_id=o.project_id AND w.id=o.worker_id
 LEFT JOIN worker_retirements r ON r.project_id=w.project_id AND r.worker_id=w.id
 WHERE o.project_id=? AND r.worker_id IS NULL ORDER BY o.worker_id LIMIT ?`, home, maxOperators)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	for rows.Next() {
		var worker string
		if err := rows.Scan(&worker); err != nil {
			return false, err
		}
		if core.ValidMessageReplayID(worker) {
			return true, nil
		}
	}
	return false, rows.Err()
}

func listIssues(store *core.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		query, err := core.QueryKeys(r, "validation_failed", "state", "limit", "stuck_work")
		if err != nil {
			core.WriteError(w, err)
			return
		}
		withStuck := false
		if values, ok := query["stuck_work"]; ok {
			if len(values) != 1 || values[0] != "true" && values[0] != "false" {
				core.WriteError(w, core.Fail("validation_failed", "Use stuck_work true or false.", 400))
				return
			}
			withStuck = values[0] == "true"
		}
		state, limit := "open", 50
		if values, ok := query["state"]; ok {
			if len(values) != 1 || values[0] != "open" && values[0] != "all" {
				core.WriteError(w, core.Fail("validation_failed", "Use state open or all.", 400))
				return
			}
			state = values[0]
		}
		if values, ok := query["limit"]; ok {
			n, err := strconv.Atoi(strings.Join(values, ","))
			if err != nil || len(values) != 1 || n < 1 || n > 100 {
				core.WriteError(w, core.Fail("validation_failed", "Use a limit from 1 through 100.", 400))
				return
			}
			limit = n
		}
		scope, err := apiroutes.Authorize(store, r)
		if err != nil {
			core.WriteError(w, err)
			return
		}
		result := IssueList{Issues: []Issue{}}
		err = store.Read(r.Context(), scope, func(ctx context.Context, tx *sql.Tx) error {
			home, err := visible(ctx, store, tx, scope, true)
			if err != nil {
				var failure *core.Error
				if errors.As(err, &failure) && failure.Code == "forbidden" {
					return nil
				}
				return err
			}
			result.Visible = true
			result.OperationsHomeProjectID = home
			if home != "" {
				result.OperatorsConfigured, err = hasDeliverableOperator(ctx, tx, home)
				if err != nil {
					return err
				}
			}
			filter := `WHERE ` + operatorIssue
			if err = tx.QueryRowContext(ctx, `SELECT count(*),count(*) FILTER (WHERE severity='critical') FROM instance_health_issues `+
				filter+` AND state='open'`).Scan(&result.OpenCount, &result.OpenCriticalCount); err != nil {
				return err
			}
			order := "state DESC,last_seen_at DESC"
			if state == "open" {
				filter += " AND state='open'"
				order = "severity='critical' DESC,last_seen_at DESC"
			}
			rows, err := tx.QueryContext(ctx, `SELECT `+issueColumns+` FROM instance_health_issues `+filter+` ORDER BY `+order+`,id LIMIT ?`, limit)
			if err != nil {
				return err
			}
			defer rows.Close()
			for rows.Next() {
				issue, err := scanIssue(rows)
				if err != nil {
					return err
				}
				result.Issues = append(result.Issues, issue)
			}
			if err := rows.Err(); err != nil {
				return err
			}
			if err := rows.Close(); err != nil {
				return err
			}
			if withStuck {
				result.StuckWork, err = readStuckReviewOperations(ctx, tx, result.Issues)
			}
			return err
		})
		respond(w, result, err)
	}
}

func readIssue(store *core.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("issue_id")
		if !issueIDPattern.MatchString(id) {
			core.WriteError(w, core.Fail("validation_failed", "Use a health_issue_ identity.", 400))
			return
		}
		if _, err := core.QueryKeys(r, "validation_failed"); err != nil {
			core.WriteError(w, err)
			return
		}
		scope, err := apiroutes.Authorize(store, r)
		if err != nil {
			core.WriteError(w, err)
			return
		}
		var issue Issue
		err = store.Read(r.Context(), scope, func(ctx context.Context, tx *sql.Tx) error {
			if _, err := visible(ctx, store, tx, scope, true); err != nil {
				return err
			}
			issue, err = scanIssue(tx.QueryRowContext(ctx, `SELECT `+issueColumns+` FROM instance_health_issues WHERE id=? AND `+operatorIssue, id))
			if errors.Is(err, sql.ErrNoRows) {
				return core.Fail("not_found", "The health issue is unavailable.", 404)
			}
			return err
		})
		respond(w, issue, err)
	}
}

func resolveIssue(store *core.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("issue_id")
		var body resolveRequest
		if err := core.ReadJSONLimit(w, r, &body, 4096); err != nil {
			core.WriteError(w, err)
			return
		}
		note := short(body.Note, 300)
		if !issueIDPattern.MatchString(id) || note == "" || note != strings.TrimSpace(body.Note) {
			core.WriteError(w, core.Fail("validation_failed", "Use a health_issue_ identity and a short non-empty note.", 400))
			return
		}
		key, err := core.IdempotencyKey(r, "idempotency_key_required")
		if err != nil {
			core.WriteError(w, err)
			return
		}
		scope, err := apiroutes.Authorize(store, r)
		if err != nil {
			core.WriteError(w, err)
			return
		}
		mutation := core.Mutation{Operation: "instance.health.resolve", Target: id, Key: key, Request: body, Authorize: func(ctx context.Context, tx *sql.Tx) error {
			_, err := visible(ctx, store, tx, scope, false)
			return err
		}}
		raw, err := store.Mutate(r.Context(), scope, mutation, func(ctx context.Context, tx *sql.Tx) (any, error) {
			issue, err := scanIssue(tx.QueryRowContext(ctx, `SELECT `+issueColumns+` FROM instance_health_issues WHERE id=? AND `+operatorIssue, id))
			if errors.Is(err, sql.ErrNoRows) {
				return nil, core.Fail("not_found", "The health issue is unavailable.", 404)
			}
			if err != nil {
				return nil, err
			}
			if issue.State == "open" {
				at := stamp(time.Now())
				resolutionNote := "closed manually: " + redact(note)
				if err = resolve(ctx, tx, issue, at, resolutionNote); err != nil {
					return nil, err
				}
				issue.State, issue.ResolvedAt, issue.ResolutionNote = "resolved", at, resolutionNote
			}
			return issue, nil
		})
		respond(w, json.RawMessage(raw), err)
	}
}

func loadSettings(ctx context.Context, tx *sql.Tx, monitor *Monitor) (Settings, error) {
	s := Settings{Operators: []Operator{}, PushConfigured: monitor != nil && monitor.config.Pusher != nil}
	err := tx.QueryRowContext(ctx, `SELECT operations_home_project_id,updated_at FROM instance_health_settings WHERE id=1`).Scan(&s.OperationsHomeProjectID, &s.UpdatedAt)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return s, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT project_id,worker_id FROM instance_operators ORDER BY project_id,worker_id LIMIT ?`, maxOperators)
	if err != nil {
		return s, err
	}
	defer rows.Close()
	for rows.Next() {
		var o Operator
		if err = rows.Scan(&o.ProjectID, &o.WorkerID); err != nil {
			return s, err
		}
		s.Operators = append(s.Operators, o)
	}
	return s, rows.Err()
}

func readSettings(store *core.Store, monitor *Monitor) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if _, err := core.QueryKeys(r, "validation_failed"); err != nil {
			core.WriteError(w, err)
			return
		}
		scope, err := apiroutes.Authorize(store, r)
		if err != nil {
			core.WriteError(w, err)
			return
		}
		var s Settings
		err = store.Read(r.Context(), scope, func(ctx context.Context, tx *sql.Tx) error {
			if _, err := visible(ctx, store, tx, scope, true); err != nil {
				return err
			}
			s, err = loadSettings(ctx, tx, monitor)
			return err
		})
		respond(w, s, err)
	}
}

// writeSettings replaces the home project and its operator workers.
func writeSettings(store *core.Store, monitor *Monitor) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var body settingsRequest
		if err := core.ReadJSONLimit(w, r, &body, 8192); err != nil {
			core.WriteError(w, err)
			return
		}
		valid := core.ValidRetainedProjectID(body.OperationsHomeProjectID) && len(body.Operators) <= maxOperators
		seen := map[string]bool{}
		for _, worker := range body.Operators {
			valid = valid && core.ValidateRetainedWorkerID(worker) == nil && core.ValidMessageReplayID(worker) && !seen[worker]
			seen[worker] = true
		}
		if !valid {
			core.WriteError(w, core.Fail("validation_failed", "Use a retained operations home project identity and at most 16 distinct inbox-capable worker identities in it.", 400))
			return
		}
		key, err := core.IdempotencyKey(r, "idempotency_key_required")
		if err != nil {
			core.WriteError(w, err)
			return
		}
		scope, err := apiroutes.Authorize(store, r)
		if err != nil {
			core.WriteError(w, err)
			return
		}
		mutation := core.Mutation{Operation: "instance.health.settings", Target: "instance", Key: key, Request: body, Authorize: func(ctx context.Context, tx *sql.Tx) error {
			if scope.BrowserSession() {
				return adminRequired()
			}
			admin, err := core.IsInstanceAdministrator(ctx, tx, scope)
			if err == nil && !admin {
				return adminRequired()
			}
			return err
		}}
		raw, err := store.Mutate(r.Context(), scope, mutation, func(ctx context.Context, tx *sql.Tx) (any, error) {
			var err error
			var exists bool
			if err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM projects WHERE id=?)`, body.OperationsHomeProjectID).Scan(&exists); err != nil {
				return nil, err
			}
			if !exists {
				return nil, core.Fail("not_found", "The operations home project is unavailable.", 404)
			}
			for _, worker := range body.Operators {
				if err = core.CheckActiveWorker(ctx, tx, body.OperationsHomeProjectID, worker); err != nil {
					return nil, err
				}
			}
			at := stamp(time.Now())
			if _, err = tx.ExecContext(ctx, `INSERT INTO instance_health_settings(id,operations_home_project_id,actor_id,updated_at) VALUES(1,?,?,?)
 ON CONFLICT(id) DO UPDATE SET operations_home_project_id=excluded.operations_home_project_id,actor_id=excluded.actor_id,updated_at=excluded.updated_at`, body.OperationsHomeProjectID, scope.PrincipalID, at); err != nil {
				return nil, err
			}
			if _, err = tx.ExecContext(ctx, `DELETE FROM instance_operators`); err != nil {
				return nil, err
			}
			for _, worker := range body.Operators {
				if _, err = tx.ExecContext(ctx, `INSERT INTO instance_operators(project_id,worker_id) VALUES(?,?)`, body.OperationsHomeProjectID, worker); err != nil {
					return nil, err
				}
			}
			return loadSettings(ctx, tx, monitor)
		})
		respond(w, json.RawMessage(raw), err)
	}
}

func testPush(store *core.Store, monitor *Monitor) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if _, err := core.IdempotencyKey(r, "idempotency_key_required"); err != nil {
			core.WriteError(w, err)
			return
		}
		scope, err := apiroutes.Authorize(store, r)
		if err != nil {
			core.WriteError(w, err)
			return
		}
		if err = store.ReadForWrite(r.Context(), scope, func(ctx context.Context, tx *sql.Tx) error {
			_, err := visible(ctx, store, tx, scope, false)
			return err
		}); err != nil {
			core.WriteError(w, err)
			return
		}
		respond(w, map[string]string{"outcome": "sent"}, monitor.TestPush(r.Context()))
	}
}
