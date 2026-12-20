package tracking_test

import (
	"context"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/tracking"
)

func TestTrackingListIndexUpgradeAndPlans(t *testing.T) {
	f := setup(t)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	db := f.store.DB()
	assertCurrent := func() {
		t.Helper()
		if ok, err := core.MatchesBaselineSchema(ctx, db); err != nil || !ok {
			t.Fatalf("exact canonical schema: %v, %v", ok, err)
		}
		var version string
		if err := db.QueryRowContext(ctx, `SELECT value FROM metadata WHERE key='schema:project_tracking'`).Scan(&version); err != nil || version != "2" {
			t.Fatalf("tracking schema version: %q, %v", version, err)
		}
	}
	assertCurrent()
	path := f.base() + "/items?limit=1&link=" + url.QueryEscape("pr:OWNER/ONE#42")
	for _, key := range []string{"A", "B"} {
		f.receipt(f.call("PUT", f.base()+"/items/"+key, f.writer, map[string]any{
			"item": map[string]any{"title": key, "position": 10, "links": []tracking.Link{
				{Type: "pr", Ref: "42", Role: "proof"},
				{Type: "pr", Ref: "42", Role: "related"},
			}},
		}), 1, "created")
	}
	for _, sql := range []string{
		"DROP INDEX tracking_milestones_order",
		"DROP INDEX tracking_milestones_state_order",
		"DROP INDEX tracking_item_links_pr_target",
		"UPDATE metadata SET value='1' WHERE key='schema:project_tracking'",
	} {
		if _, err := db.ExecContext(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	if err := tracking.EnsureSchema(ctx, f.store); err != nil {
		t.Fatal(err)
	}
	assertCurrent()
	var first, second tracking.Page[tracking.ItemSummary]
	f.decode(f.call("GET", path, f.reader, nil), 200, &first)
	if !first.HasMore || first.Cursor == "" || len(first.Items) != 1 || first.Items[0].Key != "A" {
		t.Fatalf("first PR-linked page: %+v", first)
	}
	f.decode(f.call("GET", path+"&cursor="+url.QueryEscape(first.Cursor), f.reader, nil), 200, &second)
	if second.HasMore || second.Cursor != "" || len(second.Items) != 1 || second.Items[0].Key != "B" {
		t.Fatalf("second PR-linked page: %+v", second)
	}

	explain := func(query string, args ...any) string {
		t.Helper()
		rows, err := db.QueryContext(ctx, "EXPLAIN QUERY PLAN "+query, args...)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var plan strings.Builder
		for rows.Next() {
			var id, parent, aux int
			var step string
			if err := rows.Scan(&id, &parent, &aux, &step); err != nil {
				t.Fatal(err)
			}
			plan.WriteString(step + "\n")
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		return plan.String()
	}

	expr := core.TrackingMilestoneOrderExpression
	for _, state := range []string{"", "open", "closed"} {
		index, filter := "tracking_milestones_order", ""
		args := []any{f.project}
		if state != "" {
			index, filter = "tracking_milestones_state_order", " AND state=?"
			args = append(args, state)
		}
		plan := explain("SELECT record_json,key FROM tracking_milestones INDEXED BY "+index+" WHERE project_id=?"+filter+" AND "+expr+">=? AND ("+expr+">? OR "+expr+"=? AND key>?) ORDER BY "+expr+",key LIMIT ?", append(args, 10, 10, 10, "a", 201)...)
		if !strings.Contains(plan, index) || !strings.Contains(plan, "<expr>>?") || strings.Contains(plan, "TEMP B-TREE") {
			t.Fatalf("milestone continuation (%q) must seek without a sort: %s", state, plan)
		}
	}
	plan := explain(`SELECT key FROM (SELECT DISTINCT item_key FROM tracking_item_links WHERE project_id=? AND target_type='pr' AND target_type=? AND target_ref=? COLLATE NOCASE) AS candidates CROSS JOIN tracking_items WHERE project_id=? AND tracking_items.key=candidates.item_key ORDER BY position,key LIMIT ?`, f.project, "pr", "owner/one#42", f.project, 2)
	if !strings.Contains(plan, "tracking_item_links_pr_target (project_id=? AND target_ref=?)") {
		t.Fatalf("reverse PR lookup must seek the full indexed target: %s", plan)
	}
}
