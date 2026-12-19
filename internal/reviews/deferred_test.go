package reviews

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

func TestDeferredPaginationUsesChronologyAndRetainsWireTimestamps(t *testing.T) {
	f := newAPIFixture(t)
	pull := nativePull(7)
	run := nativeRun("deferred-order")
	run.Accepted, run.Found = 0, 8
	finding := run.Findings[0]
	run.Findings = nil
	timestamps := []string{
		"2026-12-02T01:00:00+15:00",
		"",
		"2026-12-01T10:00:00.999999999Z",
		"2026-12-01T09:00:01-01:00",
		"",
		"2026-12-01T10:00:00.999999998Z",
		"2026-12-01T09:00:00.999999999-01:00",
		"2026-12-01T09:59:59.123456789Z",
	}
	for i, ts := range timestamps {
		item := finding
		item.SourceFindingID += string(rune('a' + i))
		item.Disposition, item.DecidedAt = "deferred", ts
		item.FixSHA, item.ProofNote, item.ResolvedAt = "", "", ""
		run.Findings = append(run.Findings, item)
	}
	pull.Runs = []RunInput{run}
	f.observe(t, reviewRequest(0, []PullInput{pull}), "deferred-order")
	path := "/api/v1/projects/" + f.project + "/reviews/deferred?limit=1"
	cursor := ""
	for i, want := range []int{3, 2, 6, 5, 0, 7, 1, 4} {
		next := path
		if cursor != "" {
			next += "&cursor=" + url.QueryEscape(cursor)
		}
		w := f.call(http.MethodGet, next, f.readToken, "", nil)
		var page DeferredFindings
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &page) != nil {
			t.Fatalf("page %d: %d %s", i, w.Code, w.Body)
		}
		if len(page.Items) != 1 || page.Total != 8 || page.Items[0].SourceFindingID != run.Findings[want].SourceFindingID || page.Items[0].DecidedAt != timestamps[want] || page.HasMore != (i < 7) || (page.Cursor != "") != page.HasMore {
			t.Fatalf("page %d expected input %d (%q), got %+v", i, want, timestamps[want], page)
		}
		cursor = page.Cursor
	}
}

func TestDeferredPageRejectsCorruptedSourceDateWithoutDroppingLookahead(t *testing.T) {
	f := newAPIFixture(t)
	pull := nativePull(7)
	run := nativeRun("stored-deferred-source-date")
	run.Accepted, run.Found = 0, 2
	before := run.Findings[0]
	before.Disposition, before.DecidedAt = "deferred", "2026-12-01T00:00:00Z"
	before.FixSHA, before.ProofNote, before.ResolvedAt = "", "", ""
	after := before
	after.SourceFindingID += "-broken"
	run.Findings = []Finding{before, after}
	pull.Runs = []RunInput{run}
	f.observe(t, reviewRequest(0, []PullInput{pull}), "deferred-corrupt-source")
	const stored = "2026-12-01T01:00:00.123+01:00"
	for key, value := range map[string]string{before.SourceFindingID: stored, after.SourceFindingID: "not-a-time"} {
		if _, err := f.store.DB().ExecContext(t.Context(), `UPDATE review_finding_versions SET decided_at=? WHERE project_id=? AND source_finding_id=?`, value, f.project, key); err != nil {
			t.Fatal(err)
		}
	}
	path := "/api/v1/projects/" + f.project + "/reviews/deferred?limit=1"
	w := f.call(http.MethodGet, path, f.readToken, "", nil)
	var page DeferredFindings
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &page) != nil ||
		len(page.Items) != 1 || page.Items[0].DecidedAt != stored || page.Items[0].SourceFindingID != before.SourceFindingID ||
		page.Total != 2 || !page.HasMore || page.Cursor == "" {
		t.Fatalf("valid stored row or continuation changed: %d %s", w.Code, w.Body)
	}
	w = f.call(http.MethodGet, path+"&cursor="+url.QueryEscape(page.Cursor), f.readToken, "", nil)
	if w.Code != http.StatusInternalServerError || !strings.Contains(w.Body.String(), "storage_unavailable") ||
		strings.Contains(w.Body.String(), "not-a-time") {
		t.Fatalf("corrupt source date was not a typed failure: %d %s", w.Code, w.Body)
	}
}

func TestDeferredPageValidatesProjectedReceivingDate(t *testing.T) {
	f, input, _ := nativeAdjudicationFixture(t)
	decideNativeFinding(&input.Findings[0], "routed")
	route := nativeRouteFixture(0)
	route.Disposition, route.DecidedAt = "deferred", "2026-01-01T00:05:00Z"
	route.Reason, route.Actor = "Receiving decision", "receiving-actor"
	input.Findings[0].Route = route
	if _, changed, err := applyNativeAdjudication(f, input); err != nil || !changed {
		t.Fatal("seed projected receiving decision", changed, err)
	}
	updateDecision := func(value string) {
		t.Helper()
		_, err := f.store.DB().ExecContext(t.Context(), `UPDATE review_finding_versions SET decided_at='hidden-source-text',route_json=json_set(route_json,'$.decided_at',?) WHERE project_id=? AND disposition='routed'`, value, f.project)
		if err != nil {
			t.Fatal(err)
		}
	}
	const stored = "2026-01-01T01:05:00.1Z"
	updateDecision(stored)
	path := "/api/v1/projects/" + f.project + "/reviews/deferred?pull_number=2"
	w := f.call(http.MethodGet, path, f.readToken, "", nil)
	var page DeferredFindings
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &page) != nil ||
		len(page.Items) != 1 || page.Items[0].DecidedAt != stored || page.Items[0].RouteID != route.ID {
		t.Fatalf("hidden source replaced the actual receiving decision: %d %s", w.Code, w.Body)
	}
	for _, invalid := range []string{"2026-02-30T1:05:00,1Z", "2026-01-01T01:05:00+24:61", "2026-01-01T01:05:00." + strings.Repeat("1", 51) + "Z"} {
		updateDecision(invalid)
		w = f.call(http.MethodGet, path, f.readToken, "", nil)
		if w.Code != http.StatusInternalServerError || !strings.Contains(w.Body.String(), "storage_unavailable") ||
			strings.Contains(w.Body.String(), invalid) {
			t.Fatalf("corrupt receiving date was not refused: %d %s", w.Code, w.Body)
		}
	}
}

func TestDeferredFindingsQueryUsesDeferredIndex(t *testing.T) {
	f := newAPIFixture(t)
	rows, err := f.store.DB().Query(`EXPLAIN QUERY PLAN `+fmt.Sprintf(deferredFindingsSQL, deferredRouteEntriesSQL), f.project, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var plan strings.Builder
	for rows.Next() {
		var a, b, c int
		var detail string
		if err = rows.Scan(&a, &b, &c, &detail); err != nil {
			t.Fatal(err)
		}
		plan.WriteString(detail + "\n")
	}
	if rows.Err() != nil || !strings.Contains(plan.String(), "USING INDEX review_finding_versions_deferred") {
		t.Fatal("deferred findings must read only deferred and routed versions", plan.String(), rows.Err())
	}
}
