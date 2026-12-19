package reviews

import (
	"encoding/json"
	"net/http"
	"net/url"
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
