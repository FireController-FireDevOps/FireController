package reviewexec

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
	"github.com/FireController-FireDevOps/FireController/internal/strictjson"
)

// RouteEntry is routed work with no review finding behind it: a known gap or
// outstanding item recorded on a PR, or left unassigned with target 0. It
// shares the route ID space, lists and receiving decisions and fixes.
type RouteEntry struct {
	ID               string `json:"id"`
	ProjectID        string `json:"project_id"`
	Title            string `json:"title"`
	Detail           string `json:"detail"`
	OriginPullNumber int64  `json:"origin_pull_number"`
	TargetPullNumber int64  `json:"target_pull_number"`
	Revision         int64  `json:"revision"`
	Disposition      string `json:"disposition"`
	RoutingReason    string `json:"routing_reason"`
	RoutingActorID   string `json:"routing_actor_id"`
	Reason           string `json:"reason"`
	ActorID          string `json:"actor_id"`
	DecidedAt        string `json:"decided_at"`
	FixSHA           string `json:"fix_sha"`
	ProofNote        string `json:"proof_note"`
	FixedAt          string `json:"fixed_at"`
	CreatedAt        string `json:"created_at"`
	UpdatedAt        string `json:"updated_at"`
}

// RouteEntryRequest creates an entry, or with RouteID and ExpectedRevision
// moves an existing unfixed entry to another target.
type RouteEntryRequest struct {
	// Unassigned proves deliberate zero at the typed boundary.
	Unassigned       bool   `json:"-"`
	RouteID          string `json:"route_id,omitempty"`
	ExpectedRevision int64  `json:"expected_revision,omitempty"`
	Title            string `json:"title,omitempty"`
	Detail           string `json:"detail,omitempty"`
	OriginPullNumber int64  `json:"origin_pull_number,omitempty"`
	TargetPullNumber int64  `json:"target_pull_number"`
	Reason           string `json:"reason"`
}

const maxRouteEntryDetail = 16 << 10

func (r RouteEntry) pending() bool {
	return r.Disposition == "unadjudicated" || r.Disposition == "accepted" && r.FixSHA == ""
}

func validRouteEntry(r RouteEntry) bool {
	created, createdOK := routeTimestamp(r.CreatedAt)
	updated, updatedOK := routeTimestamp(r.UpdatedAt)
	if !validFindingRouteID(r.ID) || !identifier.MatchString(r.ProjectID) || !safeText(r.Title, reviewprovider.MaxFindingTitleBytes) || strings.TrimSpace(r.Title) == "" || !safeText(r.Detail, maxRouteEntryDetail) || r.OriginPullNumber < 0 || r.OriginPullNumber > 2147483647 || !validRouteTarget(r.TargetPullNumber) || r.TargetPullNumber != 0 && r.TargetPullNumber == r.OriginPullNumber || r.Revision < 1 || !safeText(r.RoutingReason, 2048) || strings.TrimSpace(r.RoutingReason) == "" || !identifier.MatchString(r.RoutingActorID) || !createdOK || !updatedOK || updated.Before(created) || !safeText(r.Reason, 2048) || !safeText(r.ProofNote, 2048) {
		return false
	}
	switch r.Disposition {
	case "unadjudicated":
		if r.Reason != "" || r.ActorID != "" || r.DecidedAt != "" || r.FixSHA != "" {
			return false
		}
	case "accepted", "rejected", "deferred":
		decided, ok := routeTimestamp(r.DecidedAt)
		if !ok || decided.Before(created) || decided.After(updated) || !identifier.MatchString(r.ActorID) || strings.TrimSpace(r.Reason) == "" {
			return false
		}
	default:
		return false
	}
	if r.FixSHA != "" {
		fixed, ok := routeTimestamp(r.FixedAt)
		return r.Disposition == "accepted" && sha.MatchString(r.FixSHA) && strings.TrimSpace(r.ProofNote) != "" && ok && !fixed.Before(created) && !fixed.After(updated)
	}
	return r.ProofNote == "" && r.FixedAt == ""
}

// isRouteEntry reports whether a route ID names an entry rather than a routed
// finding. Both share one ID space.
func isRouteEntry(ctx context.Context, q EvidenceQuery, project, id string) (bool, error) {
	var found bool
	err := q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM review_route_entries WHERE project_id=? AND id=?)`, project, id).Scan(&found)
	return found, err
}

func readRouteEntry(ctx context.Context, q EvidenceQuery, project, id string) (RouteEntry, error) {
	var entry RouteEntry
	var origin, target, revision int64
	var pending bool
	var created, body string
	var current sql.NullString
	err := q.QueryRowContext(ctx, `SELECT e.origin_pull_number,e.target_pull_number,e.revision,e.pending,e.created_at,e.body_json,h.body_json FROM review_route_entries e LEFT JOIN review_route_entry_revisions h ON h.entry_id=e.id AND h.project_id=e.project_id AND h.revision=e.revision WHERE e.project_id=? AND e.id=?`, project, id).Scan(&origin, &target, &revision, &pending, &created, &body, &current)
	if errors.Is(err, sql.ErrNoRows) {
		return entry, core.Fail("not_found", "The route entry is unavailable in this project.", 404)
	}
	if err != nil {
		return entry, err
	}
	if len(body) > 64<<10 || strictjson.Decode([]byte(body), &entry) != nil || !validRouteEntry(entry) || encoded(entry) != body || !current.Valid || current.String != body || entry.ID != id || entry.ProjectID != project || entry.OriginPullNumber != origin || entry.TargetPullNumber != target || entry.Revision != revision || entry.pending() != pending || entry.CreatedAt != created {
		return RouteEntry{}, routeStorageError()
	}
	return entry, nil
}

func persistRouteEntry(ctx context.Context, tx *sql.Tx, scope core.Scope, entry RouteEntry, prior int64, kind string) error {
	if !validRouteEntry(entry) {
		return routeStorageError()
	}
	var result sql.Result
	var err error
	if prior == 0 {
		result, err = tx.ExecContext(ctx, `INSERT INTO review_route_entries(id,project_id,origin_pull_number,target_pull_number,revision,pending,created_at,body_json) VALUES(?,?,?,?,?,?,?,?)`, entry.ID, entry.ProjectID, entry.OriginPullNumber, entry.TargetPullNumber, entry.Revision, entry.pending(), entry.CreatedAt, encoded(entry))
	} else {
		result, err = tx.ExecContext(ctx, `UPDATE review_route_entries SET target_pull_number=?,revision=?,pending=?,body_json=? WHERE project_id=? AND id=? AND revision=?`, entry.TargetPullNumber, entry.Revision, entry.pending(), encoded(entry), scope.ProjectID, entry.ID, prior)
	}
	if err != nil {
		return err
	}
	if n, err := result.RowsAffected(); err != nil {
		return err
	} else if n != 1 {
		return conflict()
	}
	if _, err = tx.ExecContext(ctx, `INSERT INTO review_route_entry_revisions(entry_id,project_id,revision,actor_id,kind,created_at,body_json) VALUES(?,?,?,?,?,?,?)`, entry.ID, entry.ProjectID, entry.Revision, scope.PrincipalID, kind, entry.UpdatedAt, encoded(entry)); err != nil {
		return err
	}
	return core.AppendEvent(ctx, tx, scope, "review.route_entry."+kind, entry.ID, entry.Revision, struct {
		OriginPullNumber int64 `json:"origin_pull_number"`
		TargetPullNumber int64 `json:"target_pull_number"`
	}{entry.OriginPullNumber, entry.TargetPullNumber})
}

func validRouteEntryTarget(ctx context.Context, tx *sql.Tx, project string, origin, target int64) error {
	if target == 0 {
		return nil
	}
	if target == origin {
		return invalid()
	}
	c, _, err := readConfiguration(ctx, tx, project)
	if err != nil {
		return err
	}
	if !slices.Contains(c.Queue, target) {
		return invalid()
	}
	return nil
}

// CreateRouteEntry records a new route entry, or retargets an existing one.
func (e *Engine) CreateRouteEntry(ctx context.Context, scope core.Scope, key string, request RouteEntryRequest) (json.RawMessage, error) {
	raw, err := e.createRouteEntry(ctx, scope, key, request)
	if err == nil {
		e.wakeMergeGate()
	}
	return raw, err
}

func (e *Engine) createRouteEntry(ctx context.Context, scope core.Scope, key string, request RouteEntryRequest) (json.RawMessage, error) {
	if ctx == nil || e == nil || e.store == nil || !validRouteTarget(request.TargetPullNumber) || (request.TargetPullNumber == 0) != request.Unassigned || !safeText(request.Reason, 2048) || strings.TrimSpace(request.Reason) == "" {
		return nil, invalid()
	}
	if request.RouteID != "" {
		if !validFindingRouteID(request.RouteID) || request.ExpectedRevision < 1 || request.ExpectedRevision == math.MaxInt64 || request.Title != "" || request.Detail != "" || request.OriginPullNumber != 0 {
			return nil, invalid()
		}
		return e.store.Mutate(ctx, scope, core.Mutation{Operation: "reviews.route_entry.retarget", Target: request.RouteID, Key: key, Request: request}, func(ctx context.Context, tx *sql.Tx) (any, error) {
			entry, err := readRouteEntry(ctx, tx, scope.ProjectID, request.RouteID)
			if err != nil {
				return nil, err
			}
			if entry.Revision != request.ExpectedRevision || entry.FixSHA != "" {
				return nil, conflict()
			}
			if err = validRouteEntryTarget(ctx, tx, scope.ProjectID, entry.OriginPullNumber, request.TargetPullNumber); err != nil {
				return nil, err
			}
			prior := entry.Revision
			at := e.routeStamp(entry.UpdatedAt)
			entry.TargetPullNumber, entry.RoutingReason, entry.RoutingActorID = request.TargetPullNumber, request.Reason, scope.PrincipalID
			entry.Disposition, entry.Reason, entry.ActorID, entry.DecidedAt = "unadjudicated", "", "", ""
			entry.Revision++
			entry.UpdatedAt = at
			if err = persistRouteEntry(ctx, tx, scope, entry, prior, "retargeted"); err != nil {
				return nil, err
			}
			return Receipt{ID: entry.ID, State: "retargeted", Revision: entry.Revision}, nil
		})
	}
	if request.ExpectedRevision != 0 || !safeText(request.Title, reviewprovider.MaxFindingTitleBytes) || strings.TrimSpace(request.Title) == "" || !safeText(request.Detail, maxRouteEntryDetail) || request.OriginPullNumber < 0 || request.OriginPullNumber > 2147483647 {
		return nil, invalid()
	}
	return e.store.Mutate(ctx, scope, core.Mutation{Operation: "reviews.route_entry.create", Target: "route_entry", Key: key, Request: request}, func(ctx context.Context, tx *sql.Tx) (any, error) {
		if err := validRouteEntryTarget(ctx, tx, scope.ProjectID, request.OriginPullNumber, request.TargetPullNumber); err != nil {
			return nil, err
		}
		at := e.routeStamp("")
		entry := RouteEntry{ID: core.NewID("review_route"), ProjectID: scope.ProjectID, Title: request.Title, Detail: request.Detail, OriginPullNumber: request.OriginPullNumber, TargetPullNumber: request.TargetPullNumber, Revision: 1, Disposition: "unadjudicated", RoutingReason: request.Reason, RoutingActorID: scope.PrincipalID, CreatedAt: at, UpdatedAt: at}
		if err := persistRouteEntry(ctx, tx, scope, entry, 0, "created"); err != nil {
			return nil, err
		}
		return Receipt{ID: entry.ID, State: "created", Revision: 1}, nil
	})
}

// mutateRouteEntry applies a receiving decision or fix to an entry. Callers
// have already validated the request exactly as for a routed finding.
func (e *Engine) mutateRouteEntry(ctx context.Context, scope core.Scope, key, id, kind string, expected int64, request any, change func(*RouteEntry, string) error) (json.RawMessage, error) {
	raw, err := e.store.Mutate(ctx, scope, core.Mutation{Operation: "reviews.route_entry." + kind, Target: id, Key: key, Request: request}, func(ctx context.Context, tx *sql.Tx) (any, error) {
		entry, err := readRouteEntry(ctx, tx, scope.ProjectID, id)
		if err != nil {
			return nil, err
		}
		if entry.Revision != expected || entry.Revision == math.MaxInt64 {
			return nil, conflict()
		}
		at := e.routeStamp(entry.UpdatedAt)
		if err = change(&entry, at); err != nil {
			return nil, err
		}
		entry.Revision++
		entry.UpdatedAt = at
		if err = persistRouteEntry(ctx, tx, scope, entry, expected, kind); err != nil {
			return nil, err
		}
		return Receipt{ID: id, State: kind, Revision: entry.Revision}, nil
	})
	if err == nil {
		e.wakeMergeGate()
	}
	return raw, err
}

func (e *Engine) routeIsEntry(ctx context.Context, scope core.Scope, id string) (bool, error) {
	var found bool
	err := e.store.Read(ctx, scope, func(ctx context.Context, tx *sql.Tx) error {
		var err error
		found, err = isRouteEntry(ctx, tx, scope.ProjectID, id)
		return err
	})
	return found, err
}

// ReadRouteEntry reads one entry by its route ID.
func (e *Engine) ReadRouteEntry(ctx context.Context, scope core.Scope, id string) (RouteEntry, error) {
	if ctx == nil || e == nil || e.store == nil || !validFindingRouteID(id) {
		return RouteEntry{}, invalid()
	}
	var entry RouteEntry
	err := e.store.Read(ctx, scope, func(ctx context.Context, tx *sql.Tx) error {
		var err error
		entry, err = readRouteEntry(ctx, tx, scope.ProjectID, id)
		return err
	})
	return entry, err
}

// pendingRouteEntries counts open entries aimed at a PR (target) or, for
// target 0, unassigned entries found on it (origin).
func pendingRouteEntries(ctx context.Context, q EvidenceQuery, project string, pull int64, unassignedFromOrigin bool) (int64, error) {
	var count int64
	query := `SELECT count(*) FROM review_route_entries WHERE project_id=? AND target_pull_number=? AND pending=1`
	args := []any{project, pull}
	if unassignedFromOrigin {
		query = `SELECT count(*) FROM review_route_entries WHERE project_id=? AND origin_pull_number=? AND target_pull_number=0 AND pending=1`
	}
	err := q.QueryRowContext(ctx, query, args...).Scan(&count)
	return count, err
}

// KnownRouteGap is one item a reviewer should not report again on a PR: a route
// entry, or a finding routed away from, deferred or rejected on it.
type KnownRouteGap struct {
	Title  string
	Status string
}

// KnownRouteGaps lists, newest first, the route entries found on or aimed at a
// PR and the PR's findings that were routed elsewhere or deferred. Rejected ones
// come last, and never a major, which is worth a second look. Callers give them
// to a reviewer as already known. At most limit items.
func (e *Engine) KnownRouteGaps(ctx context.Context, project string, pull int64, limit int) ([]KnownRouteGap, error) {
	if ctx == nil || e == nil || e.store == nil || !validRoutePull(pull) || limit < 1 || limit > 200 {
		return nil, invalid()
	}
	var out []KnownRouteGap
	err := readOnly(ctx, e.store.DB(), func(ctx context.Context, tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `SELECT body_json FROM review_route_entries WHERE project_id=? AND (target_pull_number=? OR origin_pull_number=?) AND (pending=1 OR json_extract(body_json,'$.disposition') IN ('deferred','rejected')) ORDER BY json_extract(body_json,'$.disposition')='rejected',created_at DESC,id DESC LIMIT ?`, project, pull, pull, limit)
		if err != nil {
			return err
		}
		for rows.Next() {
			var body string
			var entry RouteEntry
			if err = rows.Scan(&body); err != nil {
				break
			}
			if strictjson.Decode([]byte(body), &entry) != nil || !validRouteEntry(entry) {
				err = routeStorageError()
				break
			}
			out = append(out, KnownRouteGap{Title: entry.Title, Status: routeEntryStatus(entry, pull)})
		}
		if err == nil {
			err = rows.Err()
		}
		rows.Close()
		if err != nil {
			return err
		}
		if len(out) >= limit {
			return nil
		}
		rows, err = tx.QueryContext(ctx, `SELECT t.title,f.disposition,coalesce(json_extract(f.route_json,'$.target_pull_number'),0)
 FROM review_current_runs c
 JOIN review_run_memberships m ON m.project_id=c.project_id AND m.id=c.id AND m.start_revision=c.start_revision
 JOIN review_finding_versions f ON f.project_id=m.project_id AND f.run_id=m.id AND f.run_version_revision=m.version_revision AND f.pull_number=m.pull_number
 JOIN review_finding_texts t ON t.project_id=f.project_id AND t.run_id=f.run_id AND t.source_finding_id=f.source_finding_id AND t.text_revision=f.text_revision
 WHERE c.project_id=? AND f.pull_number=? AND (f.disposition IN ('deferred','routed') OR f.disposition='rejected' AND t.severity IN ('info','low','medium')) ORDER BY f.disposition='rejected',f.decided_at DESC LIMIT ?`, project, pull, limit-len(out))
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var title, disposition string
			var target int64
			if err := rows.Scan(&title, &disposition, &target); err != nil {
				return err
			}
			status := "deferred"
			switch disposition {
			case "routed":
				status = routedStatus(target)
			case "rejected":
				status = rejectedStatus
			}
			out = append(out, KnownRouteGap{Title: title, Status: status})
		}
		return rows.Err()
	})
	return out, err
}

const rejectedStatus = "decided not to fix"

func routedStatus(target int64) string {
	if target == 0 {
		return "recorded as unassigned outstanding work"
	}
	return "routed to PR #" + strconv.FormatInt(target, 10)
}

func routeEntryStatus(entry RouteEntry, pull int64) string {
	switch {
	case entry.Disposition == "deferred":
		return "deferred"
	case entry.Disposition == "rejected":
		return rejectedStatus
	case entry.TargetPullNumber == pull:
		return "open on this PR"
	default:
		return routedStatus(entry.TargetPullNumber)
	}
}
