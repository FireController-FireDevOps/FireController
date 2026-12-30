package reviewexec

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
)

// Every PR waiting for a review has a place in queue order, requested or not
// (Ben, 25 Dec 2026). One that cannot take its turn is skipped.
func TestRoundProgressNumbersEveryWaitingPR(t *testing.T) {
	f := queueEnrollmentFixture(t)
	admissionSQL(t, f, `INSERT INTO workers(project_id,id,name) VALUES(?,'selection-worker','Selector')`, attemptProject)
	configureQueue(t, f, 0, 2, 4, 6, 8)
	for _, number := range []int64{2, 4, 6, 8} {
		publishPRDebtStatus(t, f, number, projectionPull(number).HeadSHA, "Synthetic PR", "success", false)
	}
	schedulingEnable(t, f, 0, true)
	schedulingPause(t, f, 6, 0, true)
	front := f.enqueue(t, attemptProject, "front-request", "hosted", 2, 1)
	read := func(query string) map[int64]RoundProgressChannel {
		t.Helper()
		w := f.request(http.MethodGet, roundProgressPath(attemptProject)+"?view=stages&"+query, f.reader, "", "")
		var out RoundProgress
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &out) != nil {
			t.Fatal(w.Code, w.Body.String())
		}
		lanes := map[int64]RoundProgressChannel{}
		for _, item := range out.Items {
			lanes[item.PullNumber] = item.Channels[0]
			if cli := item.Channels[1]; cli.Place != 0 || cli.PlaceBehind != 0 {
				t.Fatal("a lane with automatic reviews off and no request got a place", item.PullNumber, cli.Place)
			}
		}
		return lanes
	}
	check := func(name, query string, want map[int64][2]int64) {
		t.Helper()
		for number, lane := range read(query + "&include_queue_place=true") {
			if got := [2]int64{lane.Place, lane.PlaceBehind}; got != want[number] {
				t.Errorf("%s: #%d place and PR before it = %v, want %v", name, number, got, want[number])
			}
		}
	}
	const all = "pull_numbers=8,6,4,2"
	check("requested, unrequested and paused", all, map[int64][2]int64{2: {1, 0}, 4: {2, 2}, 8: {3, 4}})
	check("one row alone keeps its place", "pull_numbers=8", map[int64][2]int64{8: {3, 4}})
	for number, lane := range read(all) {
		if lane.Place != 0 || lane.PlaceBehind != 0 {
			t.Fatal("a reader that did not ask got a place", number, lane.Place)
		}
	}
	// A PR held behind its stack parent is skipped until its head changes.
	hold := func(head string) {
		t.Helper()
		admissionSQL(t, f, `INSERT INTO review_selection_decision_history(project_id,channel,phase,fingerprint,body,first_seen_at,last_seen_at,occurrences) VALUES(?,'hosted','selection',?,?,?,?,1)`, attemptProject, head,
			fmt.Sprintf(`{"candidates":[{"pull_number":4,"head_sha":%q,"outcome":"held","reason":"predecessor_unfinished","blocking_pull_number":2}]}`, head), stamp(), stamp())
	}
	hold(projectionPull(4).HeadSHA)
	check("held behind its parent", all, map[int64][2]int64{2: {1, 0}, 8: {2, 2}})
	hold("abcdefabcdefabcdefabcdefabcdefabcdefabcd")
	check("held at an older head", all, map[int64][2]int64{2: {1, 0}, 4: {2, 2}, 8: {3, 4}})
	f.start(t, attemptProject, front)
	check("the first review started", all, map[int64][2]int64{4: {1, 0}, 8: {2, 4}})
}
