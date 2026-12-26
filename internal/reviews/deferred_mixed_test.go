package reviews

import (
	"encoding/json"
	"net/http"
	"net/url"
	"testing"
)

func TestDeferredPaginationKeepsIndependentRouteEntries(t *testing.T) {
	f := newAPIFixture(t)
	pull := nativePull(7)
	run := nativeRun("deferred-mixed")
	run.Accepted = 0
	finding := &run.Findings[0]
	finding.Disposition, finding.DecidedAt = "deferred", "2026-12-01T09:00:00.999999998-01:00"
	finding.FixSHA, finding.ProofNote, finding.ResolvedAt = "", "", ""
	pull.Runs = []RunInput{run}
	f.observe(t, reviewRequest(0, []PullInput{pull}), "deferred-mixed")

	// The REST fixture installs the canonical table. Only insert inert retained
	// evidence; no routing mutation, remote provider or live store is involved.
	const route = "review_route_00000000000000000000000000000042"
	const decidedAt = "2026-12-01T10:00:00.999999999Z"
	body, err := json.Marshal(map[string]string{
		"title": "Separate route entry", "reason": "Retained on purpose",
		"actor_id": "receiving-actor", "decided_at": decidedAt, "disposition": "deferred",
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.DB().ExecContext(t.Context(),
		`INSERT INTO review_route_entries(id,project_id,origin_pull_number,target_pull_number,revision,pending,created_at,body_json)
		VALUES(?,?,?,?,?,?,?,?)`, route, f.project, 7, 8, 1, 0, decidedAt, string(body)); err != nil {
		t.Fatal(err)
	}
	const projectRoute = "review_route_00000000000000000000000000000043"
	if _, err := f.store.DB().ExecContext(t.Context(),
		`INSERT INTO review_route_entries(id,project_id,origin_pull_number,target_pull_number,revision,pending,created_at,body_json)
		VALUES(?,?,0,0,1,0,?,?)`, projectRoute, f.project, decidedAt, string(body)); err != nil {
		t.Fatal(err)
	}
	path := "/api/v1/projects/" + f.project + "/reviews/deferred?pull_number=7&limit=1"
	read := func(cursor string) DeferredFindings {
		t.Helper()
		query := path
		if cursor != "" {
			query += "&cursor=" + url.QueryEscape(cursor)
		}
		response := f.call(http.MethodGet, query, f.readToken, "", nil)
		var page DeferredFindings
		if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &page) != nil {
			t.Fatalf("deferred page: %d %s", response.Code, response.Body)
		}
		return page
	}
	filtered := path
	path = "/api/v1/projects/" + f.project + "/reviews/deferred"
	if all := read(""); all.Total != 3 || len(all.Items) != 3 || all.Items[1].RunID != projectRoute || all.Items[1].RouteID != projectRoute || all.Items[1].PullNumber != 0 {
		t.Fatalf("missing project route: %+v", all)
	}
	path = filtered
	first := read("")
	if first.Total != 2 || len(first.Items) != 1 || !first.HasMore || first.Cursor == "" ||
		first.Items[0].RunID != route || first.Items[0].Source != "route_entry" || first.Items[0].DecidedAt != decidedAt {
		t.Fatalf("route entry lost or ordered incorrectly: %+v", first)
	}
	second := read(first.Cursor)
	if second.Total != 2 || len(second.Items) != 1 || second.HasMore || second.Cursor != "" ||
		second.Items[0].SourceFindingID != finding.SourceFindingID || second.Items[0].DecidedAt != finding.DecidedAt {
		t.Fatalf("finding lost or ordered incorrectly: %+v", second)
	}
}
