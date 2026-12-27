package reviews

import (
	"context"
	"database/sql"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/apiroutes"
	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
)

// DeferredFinding is one current finding that is real but left for
// later: a source decision, a receiving PR's decision on a routed finding, or a
// deferred route entry (source route_entry, run_id and route_id its route ID).
type DeferredFinding struct {
	PullNumber       int64  `json:"pull_number"`
	RunID            string `json:"run_id"`
	SourceRunID      string `json:"source_run_id"`
	Source           string `json:"source"`
	Channel          string `json:"channel"`
	Finding          int64  `json:"finding"`
	SourceFindingID  string `json:"source_finding_id"`
	Title            string `json:"title"`
	Severity         string `json:"severity"`
	OriginalSeverity string `json:"original_severity,omitempty"`
	SeverityReason   string `json:"severity_reason,omitempty"`
	Reason           string `json:"reason"`
	Actor            string `json:"actor"`
	DecidedAt        string `json:"decided_at"`
	RouteID          string `json:"route_id,omitempty"`
	TargetPullNumber int64  `json:"target_pull_number,omitempty"`
}

// DeferredFindings is one page of deferred findings, newest decision first.
type DeferredFindings struct {
	ProjectID  string            `json:"project_id"`
	PullNumber int64             `json:"pull_number,omitempty"`
	Total      int64             `json:"total"`
	Items      []DeferredFinding `json:"items"`
	Cursor     string            `json:"cursor,omitempty"`
	HasMore    bool              `json:"has_more"`
}

// The current run pointer selects each run's latest finding versions, so a
// finding later re-decided (accepted, rejected) leaves this list at once.
// The index names the few run versions with a deferred finding (listed). Only
// those are matched with the current runs, and only their deferred findings
// are read. The run and text rows are left to the page query.
const deferredFindingsSQL = `WITH listed AS MATERIALIZED (
 SELECT DISTINCT run_id,run_version_revision FROM review_finding_versions INDEXED BY review_finding_versions_deferred WHERE project_id=?1 AND ` + core.ReviewFindingDeferredSQL + `
), found AS (
 SELECT c.pull_number,c.id AS run_id,m.version_revision AS run_version,f.position AS position,f.source_finding_id AS source_finding_id,f.text_revision AS text_revision,'' AS title,f.corrected_severity,f.severity_reason,
  CASE WHEN f.disposition='deferred' THEN f.decision_reason ELSE coalesce(json_extract(f.route_json,'$.reason'),'') END AS reason,
  CASE WHEN f.disposition='deferred' THEN f.actor ELSE coalesce(json_extract(f.route_json,'$.actor'),'') END AS actor,
  CASE WHEN f.disposition='deferred' THEN f.decided_at ELSE coalesce(json_extract(f.route_json,'$.decided_at'),'') END AS decided_at,
  CASE WHEN f.disposition='routed' THEN coalesce(json_extract(f.route_json,'$.id'),'') ELSE '' END AS route_id,
  CASE WHEN f.disposition='routed' THEN coalesce(json_extract(f.route_json,'$.target_pull_number'),0) ELSE 0 END AS target
 FROM listed l
 CROSS JOIN review_current_runs c ON c.project_id=?1 AND c.id=l.run_id
 CROSS JOIN review_run_memberships m ON m.project_id=c.project_id AND m.id=c.id AND m.start_revision=c.start_revision AND m.version_revision=l.run_version_revision
 CROSS JOIN review_finding_versions f INDEXED BY review_finding_versions_deferred ON f.project_id=?1 AND f.run_id=l.run_id AND f.run_version_revision=l.run_version_revision
 WHERE ` + core.ReviewFindingDeferredSQL + `%s)
SELECT * FROM found WHERE (?2=0 OR pull_number=?2 OR target=?2)`

// deferredRouteEntriesSQL adds deferred route entries when their table exists.
const deferredRouteEntriesSQL = `
 UNION ALL
 SELECT CASE WHEN e.origin_pull_number>0 THEN e.origin_pull_number ELSE e.target_pull_number END,e.id,0,0,'',0,json_extract(e.body_json,'$.title'),'','',
  json_extract(e.body_json,'$.reason'),json_extract(e.body_json,'$.actor_id'),json_extract(e.body_json,'$.decided_at'),e.id,e.target_pull_number
 FROM review_route_entries e
 WHERE e.project_id=?1 AND json_extract(e.body_json,'$.disposition')='deferred'`

// Strip the fraction before converting to epoch seconds: SQLite's date
// functions round sub-millisecond values. Preserve all nine fraction digits
// in a separate sort key, without changing the retained timestamp on the wire.
// Go's RFC3339 parser accepts a one-digit hour. Pad it only in the
// SQL comparison key so keyset pagination agrees with time.Parse.
const deferredTimeZoneLengthSQL = `(CASE WHEN upper(substr(sort_at,-1))='Z' THEN 1 ELSE 6 END)`
const deferredEpochSQL = `coalesce(unixepoch(substr(sort_at,1,19)||'Z') -
 CASE substr(sort_at,-6,1) WHEN '+' THEN 1 WHEN '-' THEN -1 ELSE 0 END *
 (3600*cast(substr(sort_at,-5,2) AS INTEGER)+60*cast(substr(sort_at,-2) AS INTEGER)), -9223372036854775808)`
const deferredFractionSQL = `cast(substr(substr(sort_at,21,max(0,length(sort_at)-20-` + deferredTimeZoneLengthSQL + `))||'000000000',1,9) AS INTEGER)`

// deferredPageSQL reads the decisions once for both the page and the total,
// which each of its rows carries, then the run and text of that page's rows.
func deferredPageSQL(source string) string {
	return `WITH decisions AS MATERIALIZED (` + source + `
), padded AS (
 SELECT decisions.*, CASE WHEN substr(decided_at,13,1)=':' THEN substr(decided_at,1,11)||'0'||substr(decided_at,12) ELSE decided_at END AS sort_at
 FROM decisions
), normalized AS (SELECT padded.*, ` + deferredEpochSQL + ` AS epoch, ` + deferredFractionSQL + ` AS fraction FROM padded
), page AS MATERIALIZED (SELECT * FROM normalized WHERE NOT ?3 OR (epoch,fraction)<(?4,?5) OR (epoch,fraction)=(?4,?5) AND (run_id,position)>(?6,?7)
ORDER BY epoch DESC,fraction DESC,run_id,position LIMIT ?8)
SELECT (SELECT count(*) FROM decisions),p.pull_number,p.run_id,coalesce(v.source,'route_entry'),coalesce(v.source_run_id,''),coalesce(v.channel,''),p.position,p.source_finding_id,coalesce(t.title,p.title),coalesce(nullif(p.corrected_severity,''),t.severity,''),CASE WHEN p.corrected_severity<>'' THEN t.severity ELSE '' END,p.severity_reason,p.reason,p.actor,p.decided_at,p.route_id,p.target
FROM page p
LEFT JOIN review_run_versions v ON v.project_id=?1 AND v.id=p.run_id AND v.version_revision=p.run_version
LEFT JOIN review_finding_texts t ON t.project_id=?1 AND t.run_id=p.run_id AND t.source_finding_id=p.source_finding_id AND t.text_revision=p.text_revision
ORDER BY p.epoch DESC,p.fraction DESC,p.run_id,p.position`
}

// validRetainedDeferredDecisionTime reads the bounded Go timestamp format
// accepted by historical decision producers. New observations and imports still
// use the canonical parser; this read does not rewrite the date or cursor.
func validRetainedDeferredDecisionTime(value string) bool {
	if value == "" {
		return true
	}
	if !validText(value, 64, true) {
		return false
	}
	_, err := time.Parse(time.RFC3339Nano, value)
	return err == nil
}

// ReadDeferredFindings pages the project's current deferred findings. It is a
// provider-free read of retained decisions; it changes nothing.
func ReadDeferredFindings(ctx context.Context, store *core.Store, scope core.Scope, pull int64, limit int, cursor string) (DeferredFindings, error) {
	out := DeferredFindings{ProjectID: scope.ProjectID, PullNumber: pull, Items: []DeferredFinding{}}
	if pull < 0 || pull > 2147483647 || limit < 0 || limit > 100 {
		return out, validationError("Use an optional PR number and a limit from 1 to 100.")
	}
	if limit == 0 {
		limit = 50
	}
	// Lexically ordered tokens cannot safely continue chronological pages.
	filter := "reviews.deferred:v2:" + strconv.FormatInt(pull, 10)
	after, err := store.ParseCursor(scope, filter, cursor)
	if err != nil {
		return out, err
	}
	// The cursor holds the last item's (decided_at, run_id, position) key.
	afterRun, afterPosition := "", int64(-1)
	afterEpoch, afterFraction := int64(-9223372036854775808), 0
	if after != "" {
		parts := strings.Split(after, "|")
		if len(parts) != 3 {
			return out, validationError("The cursor is invalid.")
		}
		afterRun = parts[1]
		if timestamp, parseErr := time.Parse(time.RFC3339Nano, parts[0]); parseErr == nil {
			afterEpoch, afterFraction = timestamp.Unix(), timestamp.Nanosecond()
		}
		if afterPosition, err = strconv.ParseInt(parts[2], 10, 64); err != nil {
			return out, validationError("The cursor is invalid.")
		}
	}
	err = store.Read(ctx, scope, func(ctx context.Context, tx *sql.Tx) error {
		var exists bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM sqlite_schema WHERE type='table' AND name='review_current_runs')`).Scan(&exists); err != nil || !exists {
			return err
		}
		var entries bool
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM sqlite_schema WHERE type='table' AND name='review_route_entries')`).Scan(&entries); err != nil {
			return err
		}
		query := fmt.Sprintf(deferredFindingsSQL, "")
		if entries {
			query = fmt.Sprintf(deferredFindingsSQL, deferredRouteEntriesSQL)
		}
		rows, err := tx.QueryContext(ctx, deferredPageSQL(query), scope.ProjectID, pull, after != "",
			afterEpoch, afterFraction, afterRun, afterPosition, limit+1)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var item DeferredFinding
			if err := rows.Scan(&out.Total, &item.PullNumber, &item.RunID, &item.Source, &item.SourceRunID, &item.Channel, &item.Finding, &item.SourceFindingID, &item.Title, &item.Severity, &item.OriginalSeverity, &item.SeverityReason, &item.Reason, &item.Actor, &item.DecidedAt, &item.RouteID, &item.TargetPullNumber); err != nil {
				return err
			}
			// DecidedAt is the projected source or receiving decision. The extra
			// row only proves continuation; validate it when its own page is read.
			if len(out.Items) < limit && !validRetainedDeferredDecisionTime(item.DecidedAt) {
				return core.Fail("storage_unavailable", "The stored deferred decision timestamp is invalid.", http.StatusInternalServerError)
			}
			item.OriginalSeverity = reviewprovider.ShownSeverity(item.OriginalSeverity)
			item.Severity = reviewprovider.ShownSeverity(item.Severity)
			out.Items = append(out.Items, item)
		}
		if err := rows.Err(); err != nil || after == "" || len(out.Items) != 0 {
			return err
		}
		// Only a page past the end has no row to carry a nonzero total.
		return tx.QueryRowContext(ctx, `SELECT count(*) FROM (`+query+`)`, scope.ProjectID, pull).Scan(&out.Total)
	})
	if err != nil {
		return DeferredFindings{ProjectID: scope.ProjectID, PullNumber: pull, Items: []DeferredFinding{}}, err
	}
	if len(out.Items) > limit {
		out.Items, out.HasMore = out.Items[:limit], true
		last := out.Items[limit-1]
		out.Cursor = store.Cursor(scope, filter, last.DecidedAt+"|"+last.RunID+"|"+strconv.FormatInt(last.Finding, 10))
	}
	return out, nil
}

func deferredFindings(store *core.Store) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		scope, err := apiroutes.Authorize(store, r)
		if err != nil {
			core.WriteError(w, err)
			return
		}
		query, err := core.QueryKeys(r, "validation_failed", "pull_number", "limit", "cursor")
		if err != nil {
			core.WriteError(w, err)
			return
		}
		number := func(key string) (int64, bool) {
			values, ok := query[key]
			if !ok {
				return 0, true
			}
			if len(values) != 1 {
				return 0, false
			}
			n, err := strconv.ParseInt(values[0], 10, 64)
			return n, err == nil && n > 0
		}
		pull, pullOK := number("pull_number")
		limit, limitOK := number("limit")
		cursors, hasCursor := query["cursor"]
		if !pullOK || !limitOK || hasCursor && len(cursors) != 1 || len(r.URL.RawQuery) > 4096 {
			core.WriteError(w, validationError("Use optional single pull_number, limit and cursor values."))
			return
		}
		result, err := ReadDeferredFindings(r.Context(), store, scope, pull, int(limit), query.Get("cursor"))
		if err != nil {
			core.WriteError(w, err)
			return
		}
		core.WriteJSON(w, http.StatusOK, result)
	}
}
