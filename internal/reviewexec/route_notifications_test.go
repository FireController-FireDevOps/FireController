package reviewexec

import (
	"context"
	"database/sql"
	"strings"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/inbox"
	"github.com/FireController-FireDevOps/FireController/internal/reviews"
)

func routeNotices(t *testing.T, f *attemptFixture) []string {
	t.Helper()
	rows, err := f.store.DB().Query(`SELECT body FROM inbox_messages WHERE recipient_worker_id='fixer' AND origin_kind='controller' ORDER BY sequence`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var body string
		if err := rows.Scan(&body); err != nil {
			t.Fatal(err)
		}
		out = append(out, body)
	}
	return out
}

// A finding routed to a PR reaches that PR's review worker as an inbox
// message when it needs a decision and again when it is accepted and needs a
// fix, even if the worker made the change itself: the receiving PR's own
// review may be long closed, so no wait on it would show the work.
func TestIncomingRouteNotifiesReceivingPRWorker(t *testing.T) {
	f, _, id := routeFixture(t, 2)
	if err := inbox.EnsureSchema(t.Context(), f.store); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.DB().Exec(`INSERT INTO workers(project_id,id,name) VALUES(?,'fixer','Fixer')`, attemptProject); err != nil {
		t.Fatal(err)
	}
	if err := f.store.BackgroundWrite(t.Context(), func(ctx context.Context, tx *sql.Tx) error {
		return reviews.AutoFollow(ctx, tx, core.Scope{ProjectID: attemptProject, WorkerID: "fixer"}, 4)
	}); err != nil {
		t.Fatal(err)
	}

	accepted := routeCreate(t, f, id, "route-accepted", routeRequest(0, 0, 4))
	notices := routeNotices(t, f)
	if len(notices) != 1 || !strings.Contains(notices[0], "PR #4 has an incoming finding from PR #2 (finding 0, route "+accepted.ID+").") || !strings.Contains(notices[0], "Decide it") {
		t.Fatal("new route did not reach the receiving worker", notices)
	}
	scope := followingScope(t, f, "fixer")
	raw, err := f.e.DecideFindingRoute(t.Context(), scope, "self-accept", accepted.ID, FindingRouteDecisionRequest{ExpectedRevision: adjudicationRevision(1), Disposition: "accepted", Reason: "Receiver accepts"})
	adjudicationReceipt(t, raw, err, accepted.ID, "adjudicated", 2)
	if notices = routeNotices(t, f); len(notices) != 2 || !strings.Contains(notices[1], "accepted and still needs its fix") {
		t.Fatal("accepting without a fix did not remind the receiving worker", notices)
	}
	routeFix(t, f, accepted.ID, "route-fix", 2, "", strings.Repeat("a", 40))

	rejected := routeCreate(t, f, id, "route-rejected", routeRequest(1, 1, 4))
	routeDecision(t, f, rejected.ID, "route-reject", 1, "rejected")
	if notices = routeNotices(t, f); len(notices) != 3 || !strings.Contains(notices[2], "route "+rejected.ID+")") {
		t.Fatal("fix or rejection notified, or new route was silent", notices)
	}
}

// Routing a finding and settling it each wake the merge gate; a refused change
// does not.
func TestRoutedFindingWakesMergeGate(t *testing.T) {
	f, _, id := routeFixture(t, 1)
	woken := func(want bool, why string) {
		t.Helper()
		select {
		case <-f.e.MergeGateWake():
			if !want {
				t.Fatal("unexpected merge gate wake:", why)
			}
		default:
			if want {
				t.Fatal("no merge gate wake:", why)
			}
		}
	}
	woken(true, "the fixture queued its reviews")
	woken(false, "before any route")
	route := routeCreate(t, f, id, "wake-route", routeRequest(0, 0, 4))
	woken(true, "routed")
	if _, err := f.e.DecideFindingRoute(t.Context(), f.scope(t, attemptProject, f.writer, false), "wake-stale", route.ID, FindingRouteDecisionRequest{ExpectedRevision: adjudicationRevision(9), Disposition: "rejected", Reason: "Stale"}); err == nil {
		t.Fatal("a stale decision was accepted")
	}
	woken(false, "refused decision")
	routeDecision(t, f, route.ID, "wake-reject", 1, "rejected")
	woken(true, "settled")
	raw, err := f.e.CreateRouteEntry(t.Context(), f.scope(t, attemptProject, f.writer, false), "wake-entry", RouteEntryRequest{Title: "Known gap", TargetPullNumber: 4, Reason: "Fix it there"})
	if err != nil {
		t.Fatal(string(raw), err)
	}
	woken(true, "work recorded on the PR")
	rev := int64(0)
	if _, err := f.e.ConfigureRoundControl(t.Context(), f.scope(t, attemptProject, f.writer, false), "wake-rounds", 4, "cli", RoundControlRequest{ExpectedRevision: &rev, Action: "close"}); err != nil {
		t.Fatal(err)
	}
	woken(true, "review rounds changed")
}
