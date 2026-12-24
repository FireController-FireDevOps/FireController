package reviewexec

import (
	"bytes"
	"context"
	"database/sql"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/opvars"
	"github.com/FireController-FireDevOps/FireController/internal/settingsmodel"
)

// A PR held on its moved parent is restacked silently when that is clean;
// only a conflict reaches its owner, through the same blocked-review
// condition and worded as a conflict. A PR an agent is working on is left
// alone.
func TestRestackOnlyAConflictBlocksTheOwner(t *testing.T) {
	f := newAttemptFixture(t)
	f.configure(t, attemptProject, "test-capability", 0, false)
	admissionSQL(t, f, `UPDATE projects SET github_repository_id=1 WHERE id=?`, attemptProject)
	head := strings.Repeat("a", 40)
	body := fmt.Sprintf(`{"sequence":0,"phase":"selection","outcome":"held","reason":"parent_moved","candidates":[{"pull_number":2,"head_sha":"%s","outcome":"held","reason":"parent_moved"}],"first_seen_at":"","last_seen_at":"","occurrences":0}`, head)
	admissionSQL(t, f, `INSERT INTO review_selection_decision_history(project_id,channel,phase,fingerprint,body,first_seen_at,last_seen_at,occurrences) VALUES(?,'hosted','selection','f',?,?,?,1)`, attemptProject, body, stamp(), stamp())
	t.Cleanup(func() {
		restacks.mu.Lock()
		clear(restacks.last)
		restacks.mu.Unlock()
		clear(restacks.push)
	})
	blocked := func() []BlockedPull {
		t.Helper()
		var out []BlockedPull
		if err := readOnly(t.Context(), f.e.store.DB(), func(ctx context.Context, tx *sql.Tx) error {
			var err error
			out, err = BlockedPulls(ctx, tx, time.Now().Add(-time.Hour))
			return err
		}); err != nil {
			t.Fatal(err)
		}
		return out
	}
	if got := blocked(); len(got) != 1 || got[0].PullNumber != 2 {
		t.Fatal("without restacking a moved parent blocks the owner at once", got)
	}
	result := RestackOutcome{Outcome: "conflict", NewBase: strings.Repeat("b", 40), Conflicts: []string{"shared.txt"}}
	var tried []RestackTarget
	f.e.SetRestacker("test-capability", func(_ context.Context, target RestackTarget) (RestackOutcome, error) {
		tried = append(tried, target)
		return result, nil
	})
	mux := http.NewServeMux()
	opvars.Register(mux, f.store)
	set := func(scope, value string, revision int) {
		t.Helper()
		body := fmt.Sprintf(`{"scope":%q,"value":%q,"expected_revision":%d}`, scope, value, revision)
		req := httptest.NewRequest(http.MethodPut, "/api/v1/projects/"+attemptProject+"/settings/"+settingsmodel.AutoRestack, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+f.admin)
		req.Header.Set("Idempotency-Key", fmt.Sprintf("restack-switch-%s-%d", scope, revision))
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, req)
		if w.Code != 200 {
			t.Fatalf("set %s %s: %d %s", scope, value, w.Code, w.Body.String())
		}
	}
	set("project", "on", 0)
	if got := blocked(); len(got) != 0 {
		t.Fatal("the owner was told before a restack was tried", got)
	}
	// A credential that cannot push is checked once and restacks nothing.
	checks := 0
	f.e.SetRestackPermission("test-capability", func(context.Context, int64) (bool, error) { checks++; return false, nil })
	f.e.restackPass(t.Context(), io.Discard)
	f.e.restackPass(t.Context(), io.Discard)
	if len(tried) != 0 || checks != 1 || RestackPushStatus()["test-capability/1"] {
		t.Fatal("restacked without push permission", tried, checks)
	}
	clear(restacks.push)
	f.e.SetRestackPermission("test-capability", func(context.Context, int64) (bool, error) { return true, nil })
	f.e.restackPass(t.Context(), io.Discard)
	if len(tried) != 1 || tried[0].PullNumber != 2 || tried[0].Head != head || tried[0].RepositoryID != 1 {
		t.Fatal("restack target", tried)
	}
	if got := blocked(); len(got) != 1 || !strings.Contains(got[0].RestackConflict, "conflicts in shared.txt") {
		t.Fatal("a conflict must reach the owner as a blocked review", got)
	}
	f.e.restackPass(t.Context(), io.Discard)
	if len(tried) != 1 {
		t.Fatal("a conflicting head was retried at once")
	}
	// A clean restack stays silent.
	clear(restacks.last)
	result = RestackOutcome{Outcome: "pushed", NewHead: strings.Repeat("c", 40)}
	f.e.restackPass(t.Context(), io.Discard)
	if got := blocked(); len(tried) != 2 || len(got) != 0 {
		t.Fatal("a clean restack reached the owner", got)
	}
	// Every stale queued PR restacks, parents (earlier in the walk) first;
	// the next-in-line rule (62bfccee) stranded stacks and was replaced.
	other := strings.Repeat("d", 40)
	walk := func(fingerprint string, pulls ...int64) {
		t.Helper()
		var parts []string
		for _, pull := range pulls {
			h := head
			if pull == 3 {
				h = other
			}
			parts = append(parts, fmt.Sprintf(`{"pull_number":%d,"head_sha":"%s","outcome":"held","reason":"parent_moved"}`, pull, h))
		}
		body := `{"sequence":0,"phase":"selection","outcome":"held","reason":"parent_moved","candidates":[` + strings.Join(parts, ",") + `],"first_seen_at":"","last_seen_at":"","occurrences":0}`
		admissionSQL(t, f, `INSERT INTO review_selection_decision_history(project_id,channel,phase,fingerprint,body,first_seen_at,last_seen_at,occurrences) VALUES(?,'hosted','selection',?,?,?,?,1)`, attemptProject, fingerprint, body, stamp(), stamp())
	}
	clear(restacks.last)
	walk("g", 2, 3)
	f.e.restackPass(t.Context(), io.Discard)
	if len(tried) != 4 || tried[2].PullNumber != 2 || tried[3].PullNumber != 3 {
		t.Fatal("every stale PR restacks, parents first", tried[2:])
	}
	tried = tried[:2]
	walk("i", 2)
	tried = tried[:2]
	// A front waiting on a stale ancestor gets that ancestor restacked, even
	// one further up the walk (#167 behind #140, 12 Dec 2026); a front
	// waiting on anything else restacks nothing.
	ancestor := func(fingerprint, reason string) {
		t.Helper()
		body := fmt.Sprintf(`{"sequence":0,"phase":"selection","outcome":"held","reason":"predecessor_unfinished","candidates":[{"pull_number":2,"head_sha":"%s","outcome":"held","reason":"predecessor_unfinished","blocking_pull_number":5},{"pull_number":5,"head_sha":"%s","outcome":"held","reason":"%s"}],"first_seen_at":"","last_seen_at":"","occurrences":0}`, head, other, reason)
		admissionSQL(t, f, `INSERT INTO review_selection_decision_history(project_id,channel,phase,fingerprint,body,first_seen_at,last_seen_at,occurrences) VALUES(?,'hosted','selection',?,?,?,?,1)`, attemptProject, fingerprint, body, stamp(), stamp())
	}
	clear(restacks.last)
	ancestor("j", "pull_draft")
	f.e.restackPass(t.Context(), io.Discard)
	if len(tried) != 2 {
		t.Fatal("restacked behind a front that no restack can free", tried[2:])
	}
	clear(restacks.last)
	retained := fmt.Sprintf(`{"sequence":0,"phase":"selection","outcome":"held","reason":"automatic_intent_retained","candidates":[{"pull_number":7,"head_sha":"%s","outcome":"held","reason":"automatic_intent_retained"},{"pull_number":2,"head_sha":"%s","outcome":"held","reason":"predecessor_unfinished","blocking_pull_number":5},{"pull_number":5,"head_sha":"%s","outcome":"held","reason":"parent_moved"}],"first_seen_at":"","last_seen_at":"","occurrences":0}`, strings.Repeat("e", 40), head, other)
	admissionSQL(t, f, `INSERT INTO review_selection_decision_history(project_id,channel,phase,fingerprint,body,first_seen_at,last_seen_at,occurrences) VALUES(?,'hosted','selection','k0',?,?,?,1)`, attemptProject, retained, stamp(), stamp())
	f.e.restackPass(t.Context(), io.Discard)
	if len(tried) != 3 || tried[2].PullNumber != 5 {
		t.Fatal("an already-selected PR ahead in the walk hid the stale ancestor", tried[2:])
	}
	tried = tried[:2]
	// PRs held on their own work (results to adjudicate) are not next in
	// line, so the stale PR behind them is (#143 behind #167/#163/#142).
	clear(restacks.last)
	pending := fmt.Sprintf(`{"sequence":0,"phase":"selection","outcome":"held","reason":"review_evidence_pending","candidates":[{"pull_number":7,"head_sha":"%s","outcome":"held","reason":"review_evidence_pending"},{"pull_number":2,"head_sha":"%s","outcome":"held","reason":"parent_moved"}],"first_seen_at":"","last_seen_at":"","occurrences":0}`, strings.Repeat("e", 40), head)
	admissionSQL(t, f, `INSERT INTO review_selection_decision_history(project_id,channel,phase,fingerprint,body,first_seen_at,last_seen_at,occurrences) VALUES(?,'hosted','selection','k1',?,?,?,1)`, attemptProject, pending, stamp(), stamp())
	f.e.restackPass(t.Context(), io.Discard)
	if len(tried) != 3 || tried[2].PullNumber != 2 {
		t.Fatal("a PR awaiting adjudication hid the stale PR behind it", tried[2:])
	}
	// The selected PR is recorded "ready"; the one after it is next in line.
	tried = tried[:2]
	clear(restacks.last)
	selected := fmt.Sprintf(`{"sequence":0,"phase":"selection","outcome":"selected","selected_pull_number":7,"candidates":[{"pull_number":7,"head_sha":"%s","outcome":"ready"},{"pull_number":2,"head_sha":"%s","outcome":"held","reason":"parent_moved"}],"first_seen_at":"","last_seen_at":"","occurrences":0}`, strings.Repeat("e", 40), head)
	admissionSQL(t, f, `INSERT INTO review_selection_decision_history(project_id,channel,phase,fingerprint,body,first_seen_at,last_seen_at,occurrences) VALUES(?,'hosted','selection','k2',?,?,?,1)`, attemptProject, selected, stamp(), stamp())
	f.e.restackPass(t.Context(), io.Discard)
	if len(tried) != 3 || tried[2].PullNumber != 2 {
		t.Fatal("the PR under review counted as next in line", tried[2:])
	}
	tried = tried[:2]
	clear(restacks.last)
	ancestor("k", "parent_moved")
	f.e.restackPass(t.Context(), io.Discard)
	if len(tried) != 3 || tried[2].PullNumber != 5 || tried[2].Head != other || tried[2].Reason != "parent_moved" {
		t.Fatal("the stale ancestor holding the front was not restacked", tried[2:])
	}
	walk("l", 2)
	tried = tried[:2]
	// A review that starts while the restack is being prepared stops the
	// retarget and push, and leaves no result behind, so a later pass retries.
	clear(restacks.last)
	original := f.e.restackers["test-capability"]
	prepared := 0
	f.e.SetRestacker("test-capability", func(ctx context.Context, target RestackTarget) (RestackOutcome, error) {
		prepared++
		if !target.BeforePush(ctx) {
			t.Fatal("an idle PR was not restacked")
		}
		f.start(t, attemptProject, f.enqueue(t, attemptProject, "restack-busy", "hosted", 2, 1))
		if target.BeforePush(ctx) {
			t.Fatal("restacked a PR whose review had just started")
		}
		return RestackOutcome{Outcome: "disabled"}, nil
	})
	f.e.restackPass(t.Context(), io.Discard)
	if prepared != 1 || len(restacks.last) != 0 {
		t.Fatal("a review that started meanwhile left a restack result", prepared, restacks.last)
	}
	f.e.SetRestacker("test-capability", original)
	// An agent's running review leaves the PR alone.
	f.e.restackPass(t.Context(), io.Discard)
	if len(tried) != 2 {
		t.Fatal("restacked a PR under review")
	}

	// Seed a fresh held PR and flip instance off after this pass has
	// selected it and preparation has begun.
	clear(restacks.last)
	walk("m", 3)
	var diagnostics bytes.Buffer
	var pushed, checkedLive bool
	f.e.SetRestacker("test-capability", func(ctx context.Context, target RestackTarget) (RestackOutcome, error) {
		set("instance", "off", 0)
		checkedLive = true
		if !target.BeforePush(ctx) {
			return RestackOutcome{Outcome: "disabled"}, nil
		}
		pushed = true
		return RestackOutcome{Outcome: "pushed"}, nil
	})
	f.e.restackPass(t.Context(), &diagnostics)
	if !checkedLive || pushed || !strings.Contains(diagnostics.String(), "Auto-restack off for project "+attemptProject) {
		t.Fatalf("live stop: checked=%v pushed=%v log=%q", checkedLive, pushed, diagnostics.String())
	}
	// A previously retained conflict is no longer published while off.
	restacks.last[restackKey(attemptProject, 3, other)] = restackRecord{outcome: RestackOutcome{Outcome: "conflict", Conflicts: []string{"stale.txt"}}, at: time.Now()}
	if got := blocked(); len(got) != 1 || got[0].PullNumber != 3 || got[0].RestackConflict != "" {
		t.Fatal("off did not restore the ordinary owner notice", got)
	}
	checkedLive = false
	diagnostics.Reset()
	f.e.restackPass(t.Context(), &diagnostics)
	if checkedLive || diagnostics.Len() != 0 {
		t.Fatalf("off pass attempted a restack or repeated the change log: %q", diagnostics.String())
	}

}

// A running review in either lane keeps its PR where it is, whichever lane is
// held on the moved parent. The PR's own parent may still move: a base branch
// that only gains commits doesn't stop a review. The held-back restack follows
// by itself once the review ends.
func TestRestackWaitsForAReviewInEitherLane(t *testing.T) {
	for _, lanes := range [][2]string{{"hosted", "cli"}, {"cli", "hosted"}, {"hosted", "hosted"}, {"cli", "cli"}} {
		held, running := lanes[0], lanes[1]
		t.Run(held+" held, "+running+" running", func(t *testing.T) {
			f := newAttemptFixture(t)
			f.configure(t, attemptProject, "test-capability", 0, false)
			admissionSQL(t, f, `UPDATE projects SET github_repository_id=1 WHERE id=?`, attemptProject)
			reset := func() {
				restacks.mu.Lock()
				defer restacks.mu.Unlock()
				clear(restacks.last)
				clear(restacks.push)
			}
			reset()
			t.Cleanup(reset)
			mux := http.NewServeMux()
			opvars.Register(mux, f.store)
			req := httptest.NewRequest(http.MethodPut, "/api/v1/projects/"+attemptProject+"/settings/"+settingsmodel.AutoRestack, strings.NewReader(`{"scope":"project","value":"on","expected_revision":0}`))
			req.Header.Set("Authorization", "Bearer "+f.admin)
			req.Header.Set("Idempotency-Key", "restack-lanes")
			w := httptest.NewRecorder()
			mux.ServeHTTP(w, req)
			if w.Code != 200 {
				t.Fatal(w.Code, w.Body.String())
			}
			var moved []int64
			f.e.SetRestacker("test-capability", func(ctx context.Context, target RestackTarget) (RestackOutcome, error) {
				if !target.BeforePush(ctx) {
					return RestackOutcome{Outcome: "disabled"}, nil
				}
				moved = append(moved, target.PullNumber)
				return RestackOutcome{Outcome: "skipped"}, nil
			})
			// PR 4 is stacked on PR 2; both are held on their moved parents.
			parent, child := strings.Repeat("d", 40), strings.Repeat("a", 40)
			body := fmt.Sprintf(`{"sequence":0,"phase":"selection","outcome":"held","reason":"parent_moved","candidates":[{"pull_number":2,"head_sha":"%s","outcome":"held","reason":"parent_moved"},{"pull_number":4,"head_sha":"%s","outcome":"held","reason":"parent_moved"}],"first_seen_at":"","last_seen_at":"","occurrences":0}`, parent, child)
			admissionSQL(t, f, `INSERT INTO review_selection_decision_history(project_id,channel,phase,fingerprint,body,first_seen_at,last_seen_at,occurrences) VALUES(?,?,'selection','f',?,?,?,1)`, attemptProject, held, body, stamp(), stamp())
			a := f.start(t, attemptProject, f.enqueue(t, attemptProject, "restack-lane", running, 4, 1))
			f.e.restackPass(t.Context(), io.Discard)
			if len(moved) != 1 || moved[0] != 2 {
				t.Fatal("only the parent may move while its child is under review", moved)
			}
			if _, err := f.e.Advance(t.Context(), attemptProject, a.ID, a.Revision, "failed", "process_failed", ""); err != nil {
				t.Fatal(err)
			}
			f.e.restackPass(t.Context(), io.Discard)
			if len(moved) != 2 || moved[1] != 4 {
				t.Fatal("the child was left behind after its review ended", moved)
			}
		})
	}
}
