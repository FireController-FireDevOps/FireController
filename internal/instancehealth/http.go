package instancehealth

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/apiroutes"
	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/healthidentity"
	"github.com/FireController-FireDevOps/FireController/internal/permissions"
)

var issueIDPattern = regexp.MustCompile(`^health_issue_[0-9a-f]{32}$`)
var entityIDPattern = regexp.MustCompile(`^[a-z]+_[0-9a-f]{32}$`)

const maxOperators = 16

// IssueList is the list response; home tells a browser whether to show the banner.
type IssueList struct {
	// Visible is false, with no issues, for a caller without access.
	Visible                 bool    `json:"visible"`
	OperationsHomeProjectID string  `json:"operations_home_project_id,omitempty"`
	OperatorsConfigured     bool    `json:"operators_configured"`
	Issues                  []Issue `json:"issues"`
	// StuckWork is opt-in (stuck_work=true) so strict older clients keep
	// their exact shape. Agent work waits are never in Issues.
	StuckWork []StuckWork    `json:"stuck_work,omitempty"`
	Page      *IssueListPage `json:"page,omitempty"`
}

type IssueListPage struct {
	HasMore    bool   `json:"has_more"`
	NextCursor string `json:"next_cursor,omitempty"`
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

type resolveRequest struct {
	Note string `json:"note"`
}

// Register mounts project-bound routes. Reads and resolves are for instance
// administrators and, in the operations home project, its operator workers
// and project managers. Settings are written through the settings routes.
func Register(mux apiroutes.Registrar, store *core.Store, monitor *Monitor) {
	base := "/api/v1/projects/{project_id}/health"
	apiroutes.Client(mux).HandleFunc("GET "+base+"/issues", listIssues(store))
	apiroutes.Client(mux).HandleFunc("GET "+base+"/issues/{issue_id}", readIssue(store))
	apiroutes.Client(mux).HandleFunc("POST "+base+"/issues/{issue_id}/resolve", resolveIssue(store))
	apiroutes.Client(mux).HandleFunc("GET "+base+"/settings", readSettings(store, monitor))
	apiroutes.Client(mux).HandleFunc("GET "+base+"/phone-alerts", listPhoneAlerts(store))
	apiroutes.Private(mux).HandleFunc("POST "+base+"/test-push", testPush(store, monitor))
	apiroutes.Client(mux).HandleFunc("PUT /api/v1/projects/{project_id}/workers/{worker_id}/health-issues/{kind}", reportIssue(store))
	apiroutes.Client(mux).HandleFunc("GET /api/v1/projects/{project_id}/watched-branches", readWatchedBranches(store))
	registerComputers(mux, store)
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
	Outcome string `json:"outcome"`
	Issue   *Issue `json:"issue,omitempty"`
}

// Only the guarded client requests the exact identity receipt. Keep the
// historical response and persisted idempotency receipt unchanged for older
// clients; the identity is derived from the same authoritative (kind,subject)
// tuple under native immutable IDs, not from caller display text.
type identifiedReportResult struct {
	ReportResult
	Identity string `json:"report_identity"`
}

func identifyReportReceipt(raw json.RawMessage, project, worker, kind string, body reportRequest) (identifiedReportResult, error) {
	subject := project + "/" + worker
	if body.Reference != "" {
		subject += "/" + body.Reference
	}
	var receipt ReportResult
	if len(subject) > 160 || json.Unmarshal(raw, &receipt) != nil ||
		(receipt.Outcome != body.State && !(body.State == "resolved" && receipt.Outcome == "unchanged")) ||
		(receipt.Outcome == "unchanged" && receipt.Issue != nil) ||
		(receipt.Outcome != "unchanged" && (receipt.Issue == nil || receipt.Issue.Kind != kind ||
			receipt.Issue.Subject != subject || receipt.Issue.State != body.State)) {
		return identifiedReportResult{}, core.Fail("storage_unavailable", "The retained health report receipt does not match its exact identity.", 500)
	}
	_, identity := healthidentity.Report(project, worker, kind, body.Reference)
	return identifiedReportResult{ReportResult: receipt, Identity: identity}, nil
}

// bootstrapCredentialPrefix marks the admin credential, which is otherwise shaped
// like an ordinary FireController ID.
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

// secretLike are URIs and long token-like strings.
var secretLike = regexp.MustCompile(`(?i)(?:[a-z][a-z0-9+.-]*://|\bmailto:)\S+|[A-Za-z0-9_\-]{24,}`)

// identifierLike are FireController IDs, lowercase commit or capture digests
// and snake_case error or reason codes (letters only, such as
// automation_authorization_changed), which a fault report needs and which
// are not credentials.
var identifierLike = regexp.MustCompile(`^([a-z]+(_[a-z]+)*_[0-9a-f]{32}|[0-9a-f]{40}|[0-9a-f]{64}|[a-z]+(_[a-z]+)+)$`)

// Recognize rooted paths at text boundaries, not slashes within labels.
const localPathRoot = `(?:/|~/|[A-Za-z]:[/\\]|\\\\)`

var angleLocalPathLike = regexp.MustCompile(`<` + localPathRoot + `[^<>\r\n]*>`)

var localPathLike = regexp.MustCompile(
	`(^|[\s([={,:])(?:"` + localPathRoot + `[^"\r\n]*"|'` + localPathRoot + `[^'\r\n]*'|['"]?` + localPathRoot + `[^\s'"]+)`,
)

// redact bounds reported text and drops credential values, URLs, local paths
// and token-like strings: reported details reach operators and phone pushes.
func redact(value string) string {
	value = authorizationField.ReplaceAllString(value, "${1}${2}[redacted]")
	value = credentialField.ReplaceAllString(value, "${1}${2}[redacted]")
	value = secretLike.ReplaceAllStringFunc(value, func(match string) string {
		if identifierLike.MatchString(match) && !strings.HasPrefix(match, bootstrapCredentialPrefix) {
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
		// Room for a full detail even when every character is JSON-escaped.
		if err := core.ReadJSONLimit(w, r, &body, 16<<10); err != nil {
			core.WriteError(w, err)
			return
		}
		if !ReportedKinds[kind] || !entityIDPattern.MatchString(worker) || !strings.HasPrefix(worker, "worker_") || body.State != "open" && body.State != "resolved" || len(body.Detail) > 2000 || body.Reference != "" && (kind != "controller_fault" || !referencePattern.MatchString(body.Reference)) {
			core.WriteError(w, core.Fail("validation_failed", "Report kind wake_failed, wake_stuck or controller_fault for a worker_ identity with state open or resolved and a short detail; only controller_fault takes a reference, one FireController ID.", 400))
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
		identified := r.Header.Get(healthidentity.ReportIdentityHeader) == "1"
		if identified && (!entityIDPattern.MatchString(scope.ProjectID) || !strings.HasPrefix(scope.ProjectID, "project_")) {
			core.WriteError(w, core.Fail("validation_failed", "An exact health report receipt requires a native project identity.", 400))
			return
		}
		var pendingOpening string
		raw, err := store.Mutate(r.Context(), scope, core.Mutation{Operation: "instance.health.report", Target: worker + ":" + kind, Key: key, Request: body}, func(ctx context.Context, tx *sql.Tx) (any, error) {
			// A connector reports only for workers it may act as.
			if err := core.RequireConnectorWorker(ctx, tx, scope, worker); err != nil {
				return nil, err
			}
			if err := core.CheckWorker(ctx, tx, scope.ProjectID, worker); err != nil {
				return nil, err
			}
			now := time.Now().UTC()
			subject := scope.ProjectID + "/" + worker
			if body.Reference != "" {
				subject += "/" + body.Reference
				if len(subject) > 160 {
					return nil, core.Fail("validation_failed", "Use a shorter reference. The project, worker and reference together, including both slashes, must fit in 160 characters.", 400)
				}
			}
			if body.State == "open" {
				detail := redact(body.Detail)
				if detail == "" && kind == "controller_fault" {
					detail = "Reported without detail."
				} else if detail == "" {
					detail = "Reported by the worker wake helper."
				}
				severity, err := reportSeverity(ctx, tx, kind, scope.ProjectID, worker)
				if err != nil {
					return nil, err
				}
				if err := observe(ctx, tx, operators{}, now, observation{kind: kind, subject: subject, severity: severity, escalate: reportEscalate, detail: detail, deferOpeningNotice: true}); err != nil {
					return nil, err
				}
			} else {
				issue, err := scanIssue(tx.QueryRowContext(ctx, `SELECT `+issueColumns+` FROM instance_health_issues WHERE kind=? AND subject=? AND state='open'`, kind, subject))
				if errors.Is(err, sql.ErrNoRows) {
					return ReportResult{Outcome: "unchanged"}, nil
				}
				if err != nil {
					return nil, err
				}
				ops, err := readOperators(ctx, tx)
				if err != nil {
					return nil, err
				}
				if err = resolve(ctx, tx, ops, issue, stamp(now), "reported resolved"); err != nil {
					return nil, err
				}
				// Return the episode just resolved, not whichever is latest.
				resolved, err := scanIssue(tx.QueryRowContext(ctx, `SELECT `+issueColumns+` FROM instance_health_issues WHERE id=?`, issue.ID))
				if err != nil {
					return nil, err
				}
				return ReportResult{Outcome: body.State, Issue: &resolved}, nil
			}
			issue, err := scanIssue(tx.QueryRowContext(ctx, `SELECT `+issueColumns+` FROM instance_health_issues WHERE kind=? AND subject=? ORDER BY state='open' DESC,last_seen_at DESC LIMIT 1`, kind, subject))
			if err != nil {
				return nil, err
			}
			if body.State == "open" && issue.NotifiedAt == "" {
				pendingOpening = issue.ID
			}
			return ReportResult{Outcome: body.State, Issue: &issue}, nil
		})
		if err == nil && pendingOpening != "" {
			// The report and its replay receipt are committed. If delivery fails,
			// the pending issue stays visible and the monitor retries its notice.
			_ = deliverReportedOpening(r.Context(), store, pendingOpening)
		}
		if err == nil && identified {
			receipt, err := identifyReportReceipt(raw, scope.ProjectID, worker, kind, body)
			respond(w, receipt, err)
			return
		}
		respond(w, json.RawMessage(raw), err)
	}
}

// reportSeverity makes a wake problem of an operator critical at once: its
// notice lands in the inbox of the very chat that could not be woken, so the
// phone has to carry it.
func reportSeverity(ctx context.Context, tx *sql.Tx, kind, project, worker string) (string, error) {
	if kind == "controller_fault" {
		return "warning", nil
	}
	ops, err := readOperators(ctx, tx)
	if err == nil && project == ops.home && slices.Contains(ops.workers, worker) {
		return "critical", nil
	}
	return "warning", err
}

// ObserveWake records the server's own wake of a hosted chat (MCP Events) as
// the wake helper reports its wakes: a failure opens wake_failed for the
// worker, an empty detail clears it.
func ObserveWake(ctx context.Context, store *core.Store, project, worker, detail string) error {
	const kind = "wake_failed"
	subject := project + "/" + worker
	if detail == "" {
		// Most wakes have nothing to clear; do not take the writer for them.
		var open bool
		if err := store.DB().QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM instance_health_issues WHERE kind=? AND subject=? AND state='open')`, kind, subject).Scan(&open); err != nil || !open {
			return err
		}
	}
	return store.BackgroundWrite(ctx, func(ctx context.Context, tx *sql.Tx) error {
		ops, err := readOperators(ctx, tx)
		if err != nil {
			return err
		}
		now := time.Now().UTC()
		if detail != "" {
			severity, err := reportSeverity(ctx, tx, kind, project, worker)
			if err != nil {
				return err
			}
			return observe(ctx, tx, ops, now, observation{kind: kind, subject: subject, severity: severity, escalate: reportEscalate, detail: redact(detail)})
		}
		issue, err := readOpenIssue(ctx, tx, kind, subject)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		return resolve(ctx, tx, ops, issue, stamp(now), "a later wake worked or the subscription ended")
	})
}

func respond(w http.ResponseWriter, value any, err error) {
	if err != nil {
		core.WriteError(w, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, value)
}

func forbidden() error {
	return core.Fail("forbidden", "Instance health is visible to instance administrators, the operations home project's managers and, in that project, its operator workers.", 403)
}

func adminRequired() error {
	return core.Fail("instance_admin_required", "Changing instance health settings requires an instance administrator.", 403)
}

// visible checks the caller inside its authorized snapshot: an instance
// administrator or a manager of the operations home project, from any
// project, or in the operations home project a configured operator worker.
func visible(ctx context.Context, tx *sql.Tx, scope core.Scope) (string, error) {
	var home string
	err := tx.QueryRowContext(ctx, `SELECT operations_home_project_id FROM instance_health_settings WHERE id=1`).Scan(&home)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", err
	}
	if home != "" {
		if home == scope.ProjectID && scope.WorkerID != "" {
			var operator bool
			if err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM instance_operators WHERE project_id=? AND worker_id=?)`, home, scope.WorkerID).Scan(&operator); err != nil {
				return "", err
			}
			if operator {
				return home, nil
			}
		}
		// The same person managing the operations home project sees platform
		// faults from every project they open. A worker credential is bound to
		// its own project, so outside the home project it is checked as none.
		worker := scope.WorkerID
		if home != scope.ProjectID {
			worker = ""
		}
		if err = core.CheckProjectAdministrator(ctx, tx, home, scope.PrincipalID, worker); err == nil {
			return home, nil
		}
		var failure *core.Error
		if !errors.As(err, &failure) || failure.Code != "forbidden" {
			return "", err
		}
	}
	admin, err := apiroutes.InstanceCondition(ctx, tx, scope, permissions.HealthVisible)
	if err != nil {
		return "", err
	}
	if !admin {
		return "", forbidden()
	}
	return home, nil
}

func listIssues(store *core.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		query, err := core.QueryKeys(r, "validation_failed", "state", "limit", "stuck_work", "pagination", "cursor")
		if err != nil {
			core.WriteError(w, err)
			return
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
		withStuck := false
		if values, ok := query["stuck_work"]; ok {
			if len(values) != 1 || values[0] != "true" {
				core.WriteError(w, core.Fail("validation_failed", "Use stuck_work=true.", 400))
				return
			}
			withStuck = true
		}
		scope, err := apiroutes.Authorize(store, r)
		if err != nil {
			core.WriteError(w, err)
			return
		}
		paged := query.Has("pagination")
		if (paged && (len(query["pagination"]) != 1 || query.Get("pagination") != "cursor-v1" || withStuck)) ||
			(query.Has("cursor") && (!paged || len(query["cursor"]) != 1 || query.Get("cursor") == "")) {
			core.WriteError(w, core.Fail("validation_failed", "Use pagination=cursor-v1 without stuck_work; cursor requires pagination.", 400))
			return
		}
		filterKey := "health-issues/cursor-v1/" + state
		result := IssueList{Issues: []Issue{}}
		err = store.Read(r.Context(), scope, func(ctx context.Context, tx *sql.Tx) error {
			// Stuck work is this project's own work, for anyone who can read
			// the project. Platform faults are for the operators only.
			if withStuck {
				if result.StuckWork, err = readStuckWork(ctx, tx, scope.ProjectID); err != nil {
					return err
				}
			}
			home, err := visible(ctx, tx, scope)
			var failure *core.Error
			if errors.As(err, &failure) && failure.Code == "forbidden" {
				// Browsers ask from every project; a caller without access
				// learns only that, without an error response.
				return appendStuckReviews(ctx, tx, &result, scope.ProjectID, withStuck)
			}
			if err != nil {
				return err
			}
			result.Visible, result.OperationsHomeProjectID = true, home
			if home != "" {
				if err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM instance_operators WHERE project_id=?)`, home).Scan(&result.OperatorsConfigured); err != nil {
					return err
				}
			}
			// Agent work waits (owned conditions) are not health issues.
			filter := `WHERE state='open' AND ` + operatorIssue
			if state == "all" {
				filter = `WHERE ` + operatorIssue
			}
			order, scanLimit := "state DESC,last_seen_at DESC", limit
			args := []any{}
			if paged {
				order += ",id DESC"
				scanLimit++
				if cursor := query.Get("cursor"); cursor != "" {
					after, err := store.ParseCursor(scope, filterKey, cursor)
					if err != nil {
						return err
					}
					var key []string
					if json.Unmarshal([]byte(after), &key) != nil || len(key) != 3 ||
						(key[0] != "open" && key[0] != "resolved") || key[1] == "" || !issueIDPattern.MatchString(key[2]) {
						return core.Fail("validation_failed", "The cursor does not match this instance, principal, project and filter.", 400)
					}
					filter += ` AND (state,last_seen_at,id) < (?,?,?)`
					args = append(args, key[0], key[1], key[2])
				}
			}
			args = append(args, scanLimit)
			rows, err := tx.QueryContext(ctx, `SELECT `+issueColumns+` FROM instance_health_issues `+filter+` ORDER BY `+order+` LIMIT ?`, args...)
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
			if err = rows.Err(); err != nil {
				return err
			}
			if paged {
				result.Page = &IssueListPage{HasMore: len(result.Issues) > limit}
				if result.Page.HasMore {
					result.Issues = result.Issues[:limit]
					last := result.Issues[limit-1]
					key, err := json.Marshal([3]string{last.State, last.LastSeenAt, last.ID})
					if err != nil {
						return err
					}
					result.Page.NextCursor = store.Cursor(scope, filterKey, string(key))
				}
			}
			if err = rows.Close(); err != nil {
				return err
			}
			return appendStuckReviews(ctx, tx, &result, scope.ProjectID, withStuck)
		})
		respond(w, result, err)
	}
}

// appendStuckReviews adds the project's stalled review operations to its stuck
// work, linked to the controller faults this caller can see.
func appendStuckReviews(ctx context.Context, tx *sql.Tx, result *IssueList, project string, withStuck bool) error {
	if !withStuck {
		return nil
	}
	reviews, err := readStuckReviewOperations(ctx, tx, result.Issues, project)
	if err != nil {
		return err
	}
	result.StuckWork = append(result.StuckWork, reviews...)
	return nil
}

func readIssue(store *core.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id := r.PathValue("issue_id")
		if !issueIDPattern.MatchString(id) {
			core.WriteError(w, core.Fail("validation_failed", "Use a health_issue_ identity.", 400))
			return
		}
		// Older strict clients refuse unknown fields, so a controller_fault's
		// triage bundle is added only on this explicit opt-in.
		query, err := core.QueryKeys(r, "validation_failed", "triage")
		if err != nil {
			core.WriteError(w, err)
			return
		}
		withTriage := query.Get("triage") == "true"
		if query.Has("triage") && !withTriage {
			core.WriteError(w, core.Fail("validation_failed", "Use triage=true or omit it.", 400))
			return
		}
		scope, err := apiroutes.Authorize(store, r)
		if err != nil {
			core.WriteError(w, err)
			return
		}
		var issue Issue
		err = store.Read(r.Context(), scope, func(ctx context.Context, tx *sql.Tx) error {
			if _, err := visible(ctx, tx, scope); err != nil {
				return err
			}
			issue, err = scanIssue(tx.QueryRowContext(ctx, `SELECT `+issueColumns+` FROM instance_health_issues WHERE id=? AND kind NOT IN (?,?,?)`, id, jobBlockedKind, jobQuietKind, workerStartupKind))
			if errors.Is(err, sql.ErrNoRows) {
				return core.Fail("not_found", "The health issue is unavailable.", 404)
			}
			if err != nil || !withTriage {
				return err
			}
			issue.Triage, err = buildTriage(ctx, tx, issue, time.Now().UTC())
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
		raw, err := store.Mutate(r.Context(), scope, core.Mutation{Operation: "instance.health.resolve", Target: id, Key: key, Request: body}, func(ctx context.Context, tx *sql.Tx) (any, error) {
			if _, err := visible(ctx, tx, scope); err != nil {
				return nil, err
			}
			issue, err := scanIssue(tx.QueryRowContext(ctx, `SELECT `+issueColumns+` FROM instance_health_issues WHERE id=? AND kind NOT IN (?,?,?)`, id, jobBlockedKind, jobQuietKind, workerStartupKind))
			if errors.Is(err, sql.ErrNoRows) {
				return nil, core.Fail("not_found", "The health issue is unavailable.", 404)
			}
			if err != nil {
				return nil, err
			}
			if issue.State == "open" {
				ops, err := readOperators(ctx, tx)
				if err != nil {
					return nil, err
				}
				at := stamp(time.Now())
				if err = resolve(ctx, tx, ops, issue, at, "closed manually: "+note); err != nil {
					return nil, err
				}
				issue.State, issue.ResolvedAt, issue.ResolutionNote = "resolved", at, short("closed manually: "+note, 400)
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
			if _, err := visible(ctx, tx, scope); err != nil {
				return err
			}
			s, err = loadSettings(ctx, tx, monitor)
			return err
		})
		respond(w, s, err)
	}
}

func testPush(store *core.Store, monitor *Monitor) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		scope, err := apiroutes.Authorize(store, r)
		if err != nil {
			core.WriteError(w, err)
			return
		}
		if err = store.Read(r.Context(), scope, func(ctx context.Context, tx *sql.Tx) error {
			_, err := visible(ctx, tx, scope)
			return err
		}); err != nil {
			core.WriteError(w, err)
			return
		}
		respond(w, map[string]string{"outcome": "sent"}, monitor.TestPush(r.Context()))
	}
}
