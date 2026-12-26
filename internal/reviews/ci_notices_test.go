package reviews

import (
	"context"
	"database/sql"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/inbox"
)

type sentCINotice struct{ worker, body, kind string }

func sentCINotices(t *testing.T, f *apiFixture) []sentCINotice {
	t.Helper()
	rows, err := f.store.DB().Query(`SELECT m.recipient_worker_id,m.body,coalesce(c.kind||':'||c.quiet,'') FROM inbox_messages m
 LEFT JOIN inbox_branch_notices c ON c.project_id=m.project_id AND c.message_id=m.id ORDER BY m.sequence`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []sentCINotice
	for rows.Next() {
		var n sentCINotice
		if err := rows.Scan(&n.worker, &n.body, &n.kind); err != nil {
			t.Fatal(err)
		}
		out = append(out, n)
	}
	return out
}

func settleCI(t *testing.T, f *apiFixture, p PullInput, result CIResult) {
	t.Helper()
	pins := sourcePins(t, f, 1)
	if err := f.store.BackgroundWrite(t.Context(), func(ctx context.Context, tx *sql.Tx) error {
		_, err := PublishSourceStatus(ctx, tx, core.Scope{ProjectID: f.project, PrincipalID: "service-lifecycle-sync"}, 701, pins, []SourceStatus{{Pull: p, CIState: "pending", CI: result, Mergeability: "unknown"}})
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func rememberWait(t *testing.T, f *apiFixture, worker, head string, started time.Time) {
	t.Helper()
	if err := f.store.BackgroundWrite(t.Context(), func(ctx context.Context, tx *sql.Tx) error {
		return RememberCIWait(ctx, tx, core.Scope{ProjectID: f.project, PrincipalID: "principal-test", WorkerID: worker}, worker, 1, head, started)
	}); err != nil {
		t.Fatal(err)
	}
}

func recipients(notices []sentCINotice) []string {
	var out []string
	for _, n := range notices {
		out = append(out, n.worker)
	}
	slices.Sort(out)
	return out
}

// The stored CI state stays pending throughout: the message follows the head's
// settled CI, not the required-check verdict a review gate can hold open.
func TestCINoticeGoesToWaitersThenOwnerThenQueueOwner(t *testing.T) {
	const queueOwner = `INSERT INTO project_roles VALUES(?,'review-queue-owner','uninvolved',1,'test','2026-01-01T00:00:00Z')`
	for _, tc := range []struct {
		name   string
		setup  func(*testing.T, *apiFixture, string)
		result CIResult
		want   []string
	}{
		{name: "assigned worker before the queue owner", want: []string{"participant"}},
		{name: "queue owner without an assigned worker", want: []string{"uninvolved"}, setup: func(t *testing.T, f *apiFixture, _ string) {
			if _, err := f.store.DB().Exec(`DELETE FROM review_pr_followers`); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "every waiting worker, also one that muted the PR", want: []string{"muted", "uninvolved"}, setup: func(t *testing.T, f *apiFixture, head string) {
			rememberWait(t, f, "muted", head, time.Now())
			rememberWait(t, f, "uninvolved", head, time.Now())
			rememberWait(t, f, "retired", head, time.Now())
		}},
		{name: "a wait on another head does not count", want: []string{"participant"}, setup: func(t *testing.T, f *apiFixture, _ string) {
			rememberWait(t, f, "uninvolved", strings.Repeat("e", 40), time.Now())
		}},
		{name: "an expired wait does not count", want: []string{"participant"}, setup: func(t *testing.T, f *apiFixture, head string) {
			rememberWait(t, f, "uninvolved", head, time.Now())
			if _, err := f.store.DB().Exec(`UPDATE review_ci_waits SET expires_at='2026-01-01T00:00:00Z'`); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "an open wait that returns the result needs no message", result: CIResult{Answered: []string{"uninvolved"}}},
		{name: "an open wait that does not return it gets the message", result: CIResult{Waiting: []string{"uninvolved"}}, want: []string{"uninvolved"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := noticeFixture(t, "open")
			if _, err := f.store.DB().Exec(queueOwner, f.project); err != nil {
				t.Fatal(err)
			}
			p := sourcePull(1, "CI")
			settleCI(t, f, p, CIResult{})
			if tc.setup != nil {
				tc.setup(t, f, p.HeadSHA)
			}
			tc.result.State = "failure"
			settleCI(t, f, p, tc.result)
			settleCI(t, f, p, CIResult{State: "failure"})
			if got := recipients(sentCINotices(t, f)); !slices.Equal(got, tc.want) {
				t.Fatalf("sent to %v, want %v", got, tc.want)
			}
		})
	}
}

// A failure that no code change caused waits quietly in the inbox, and so does
// the pass that settles it. A failing rerun of it is a real failure and wakes.
func TestCINoticeWithoutCodeChangeIsQuiet(t *testing.T) {
	f := noticeFixture(t, "open")
	p := sourcePull(1, "CI")
	settleCI(t, f, p, CIResult{State: "success"})
	settleCI(t, f, p, CIResult{State: "failure", Unchanged: true})
	settleCI(t, f, p, CIResult{State: "failure", Unchanged: true})
	settleCI(t, f, p, CIResult{State: "success"})
	settleCI(t, f, p, CIResult{State: "failure"})
	got := sentCINotices(t, f)
	want := []struct{ body, kind string }{
		{"CI passed on PR #1 at head", ""},
		{"CI failed without a code change on PR #1", "ci_unchanged:1"},
		{"CI passed again on PR #1", "ci_unchanged:1"},
		{"CI failed on PR #1 at head", ""},
	}
	if len(got) != len(want) {
		t.Fatalf("sent %d notices, want %d: %+v", len(got), len(want), got)
	}
	for i, w := range want {
		if !strings.HasPrefix(got[i].body, w.body) || got[i].kind != w.kind || got[i].worker != "participant" {
			t.Errorf("notice %d: %+v, want %+v", i, got[i], w)
		}
	}
	summary, err := inbox.ReadConnectorWakeSummary(t.Context(), f.store.DB(), f.project, "participant", time.Now())
	if err != nil || summary.Pending != 2 {
		t.Fatalf("%d messages wake the worker, want the 2 real results: %v", summary.Pending, err)
	}
}

// A run that only lacked a machine says so instead of "failed", and the real
// result still follows, whichever it is.
func TestCINoticeSaysWhenGitHubHadNoMachine(t *testing.T) {
	for _, after := range []struct{ state, body string }{{"success", "CI passed on PR #1"}, {"failure", "CI failed on PR #1 at head"}} {
		f := noticeFixture(t, "open")
		p := sourcePull(1, "CI")
		missing := CIResult{State: "failure", NoMachine: []string{"Native smoke (macos-latest)"}}
		started := time.Now().Add(-time.Minute)
		settleCI(t, f, p, missing)
		settleCI(t, f, p, missing)
		// A wait that was open meanwhile gets the same message when it ends.
		rememberWait(t, f, "uninvolved", p.HeadSHA, started)
		settleCI(t, f, p, CIResult{State: after.state})
		settleCI(t, f, p, CIResult{State: after.state})
		got := sentCINotices(t, f)
		if len(got) != 3 {
			t.Fatalf("sent %d notices, want 3: %+v", len(got), got)
		}
		for i, want := range []string{"No test failed, but GitHub had no free machine for Native smoke (macos-latest).", "No test failed, but GitHub had no free machine for one of its jobs.", after.body} {
			if !strings.Contains(got[i].body, want) || got[i].kind != "" {
				t.Errorf("notice %d: %+v, want %q", i, got[i], want)
			}
		}
		if got[0].worker != "participant" || got[1].worker != "uninvolved" || got[2].worker != "uninvolved" {
			t.Error("wrong readers", recipients(got))
		}
	}
}

// The same new run on a moved base may fail because of that base.
func TestCINoticeOnMovedBaseIsARealFailure(t *testing.T) {
	f := noticeFixture(t, "open")
	p := sourcePull(1, "CI")
	settleCI(t, f, p, CIResult{State: "success"})
	p.BaseSHA = strings.Repeat("d", 40)
	settleCI(t, f, p, CIResult{State: "failure", Unchanged: true})
	if got := sentCINotices(t, f); len(got) != 2 || got[1].kind != "" || !strings.HasPrefix(got[1].body, "CI failed on PR #1") {
		t.Fatal(got)
	}
}

// A result announced while a wait was still open reaches that worker when the
// wait ends, once.
func TestCIWaitEndingAfterTheResultStillGetsIt(t *testing.T) {
	f := noticeFixture(t, "open")
	p := sourcePull(1, "CI")
	before := time.Now().Add(-time.Second)
	settleCI(t, f, p, CIResult{State: "success"})
	rememberWait(t, f, "uninvolved", p.HeadSHA, before)
	rememberWait(t, f, "uninvolved", p.HeadSHA, before)
	if got := recipients(sentCINotices(t, f)); !slices.Equal(got, []string{"participant", "uninvolved"}) {
		t.Fatal(got)
	}
	if _, err := f.store.DB().Exec(`INSERT INTO review_ci_gate_only_failures(project_id,pull_number,head_sha) SELECT project_id,pull_number,head_sha FROM review_ci_results`); err != nil {
		t.Fatal(err)
	}
	p.State = "merged"
	settleCI(t, f, p, CIResult{})
	var left int
	if err := f.store.DB().QueryRow(`SELECT (SELECT count(*) FROM review_ci_waits)+(SELECT count(*) FROM review_ci_results)+(SELECT count(*) FROM review_ci_gate_only_failures)`).Scan(&left); err != nil || left != 0 {
		t.Fatalf("%d CI rows left after the merge: %v", left, err)
	}
}

// A wait that starts after the result was announced has nothing new to see, so
// its worker is told the result it missed and when, once, and still hears a
// later rerun. A worker who has the message is not told again.
func TestCIWaitStartedAfterTheResultIsToldOnceAndStillHearsARerun(t *testing.T) {
	f := noticeFixture(t, "open")
	p := sourcePull(1, "CI")
	settleCI(t, f, p, CIResult{State: "failure"})
	later := time.Now().Add(time.Second)
	for range 2 {
		rememberWait(t, f, "uninvolved", p.HeadSHA, later)
		rememberWait(t, f, "participant", p.HeadSHA, later)
	}
	sent := sentCINotices(t, f)
	if got := recipients(sent); !slices.Equal(got, []string{"participant", "uninvolved"}) {
		t.Fatal(got)
	}
	if strings.Contains(sent[0].body, "before your wait started") || !strings.Contains(sent[1].body, "CI failed on") || !strings.Contains(sent[1].body, "before your wait started") {
		t.Fatal(sent)
	}
	settleCI(t, f, p, CIResult{State: "success"})
	sent = sentCINotices(t, f)
	if got := recipients(sent[2:]); !slices.Equal(got, []string{"participant", "uninvolved"}) || !strings.Contains(sent[3].body, "CI passed on") {
		t.Fatal(sent)
	}
}
