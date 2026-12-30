package reviews

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// A review's own page and its PR's page must give it the same number, however
// the reviews were recorded.
func TestRunDetailNumbersCompletedRoundsLikeThePRPage(t *testing.T) {
	f := newAPIFixture(t)
	pull := nativePull(1)
	for _, item := range []struct{ id, channel, outcome, finished string }{
		{"late", "cli", "completed", "2026-01-01T09:00:00Z"},
		{"early", "cli", "completed", "2026-01-01T03:00:00Z"},
		{"failed", "cli", "failed", "2026-01-01T04:00:00Z"},
		{"hosted", "hosted", "completed", "2026-01-01T05:00:00Z"},
		{"offset", "cli", "completed", "2026-01-01T16:00:00+12:00"},
	} {
		run := nativeRun(item.id)
		run.Channel, run.Outcome, run.FinishedAt = item.channel, item.outcome, item.finished
		run.StartedAt = "2026-01-01T00:00:00Z"
		if item.outcome == "failed" {
			run.Complete, run.Finalized = false, false
		}
		pull.Runs = append(pull.Runs, run)
	}
	historyObservationPost(t, f, reviewRequest(0, []PullInput{pull}), "rounds")

	var timeline RunsResponse
	currentFindingsDisplayRead(t, f, "/pulls/1/runs?view=timeline", &timeline)
	left := map[string]int64{}
	for _, run := range timeline.Items {
		if run.Outcome == "completed" {
			left[run.Channel]++
		}
	}
	seen := map[string]int64{}
	for _, run := range timeline.Items {
		var want int64
		if run.Outcome == "completed" {
			want = left[run.Channel]
			left[run.Channel]--
		}
		var detail RunDetailResponse
		currentFindingsDisplayRead(t, f, "/runs/"+run.ID+"?view=display&page=true", &detail)
		if detail.Round != want {
			t.Errorf("%s: the review's page says round %d, the PR's page %d", run.SourceRunID, detail.Round, want)
		}
		seen[run.SourceRunID] = detail.Round
		// An older client rejects a field it does not know.
		detail = RunDetailResponse{}
		if body := currentFindingsDisplayRead(t, f, "/runs/"+run.ID+"?page=true", &detail); strings.Contains(string(body), `"round"`) {
			t.Error("a client that did not ask was sent the round")
		}
	}
	if seen["early"] != 1 || seen["offset"] != 2 || seen["late"] != 3 || seen["hosted"] != 1 || seen["failed"] != 0 {
		t.Fatal("rounds are not in the order the reviews finished", seen)
	}
	for _, mode := range []string{"header", "display", "timing"} {
		path := importBase(f) + "/runs/" + timeline.Items[0].ID + "?page=true"
		if mode == "display" {
			path += "&view=display"
		}
		r := httptest.NewRequest(http.MethodGet, path, nil)
		r.Header.Set("Authorization", "Bearer "+f.readToken)
		if mode == "timing" {
			r.Header.Set(displayStartHeader, "v2")
		}
		if mode != "display" {
			r.Header.Set("X-FC-Run-Round", "1")
		}
		w := httptest.NewRecorder()
		f.mux.ServeHTTP(w, r)
		if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"round":3`) {
			t.Fatal("an agent that asked did not get the round", mode, w.Code, w.Body.String())
		}
	}
}
