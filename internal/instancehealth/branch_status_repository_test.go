package instancehealth_test

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/instancehealth"
	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
)

type statusRepositoryFixture struct {
	branchFixture
	statuses             []reviewprovider.CICommitStatus
	confirmationStatuses []reviewprovider.CICommitStatus
	statusReads          int
	replaceOnActionsRead int
	actionsReads         int
}

func (p *statusRepositoryFixture) CIResults(_ context.Context, repo, head string) (reviewprovider.CIResultInventory, error) {
	p.statusReads++
	statuses := p.statuses
	if p.confirmationStatuses != nil && p.statusReads%2 == 0 {
		statuses = p.confirmationStatuses
	}
	return reviewprovider.CIResultInventory{Repository: repo, HeadSHA: head, Statuses: statuses}, nil
}

func (p *statusRepositoryFixture) ActionsRunsForHead(ctx context.Context, repo string, id int64, head string) (reviewprovider.ActionsHeadInventory, error) {
	p.actionsReads++
	if p.actionsReads == p.replaceOnActionsRead {
		p.repositoryID = 999
	}
	return p.branchFixture.ActionsRunsForHead(ctx, repo, id, head)
}

func TestWatchedBranchStatusContextAndFinalRepositoryBinding(t *testing.T) {
	f := setup(t)
	if _, err := f.store.DB().Exec(`INSERT INTO project_watched_branches VALUES(?, '["develop"]',1,'test','2026-01-01T00:00:00Z')`, f.home); err != nil {
		t.Fatal(err)
	}
	old := reviewprovider.CICommitStatus{ID: 1, Context: "Build", State: "failure"}
	good := reviewprovider.CICommitStatus{ID: 2, Context: "build", State: "success"}
	other := reviewprovider.CICommitStatus{ID: 3, Context: "OtherCi", State: "failure"}
	p := &statusRepositoryFixture{branchFixture: branchFixture{head: strings.Repeat("a", 40), statusOnly: true}, statuses: []reviewprovider.CICommitStatus{old}}
	m := instancehealth.New(f.store, instancehealth.Config{BranchCI: func(context.Context, string) instancehealth.BranchCIReader { return p }})
	check := func(want, detail string) string {
		t.Helper()
		p.statusReads = 0
		if err := m.Check(t.Context()); err != nil {
			t.Fatal(err)
		}
		for _, issue := range issues(t, f.store) {
			if issue.Kind == "branch_ci_failed" && issue.Subject == f.home+" develop" && issue.State == want {
				if detail != "" {
					var state string
					err := f.store.DB().QueryRow(`SELECT value FROM metadata WHERE key=?`, "instance_health:branch_ci:"+f.home+" develop").Scan(&state)
					if err != nil {
						t.Fatal(err)
					}
					var retained struct {
						Failed []string `json:"failed"`
					}
					if err := json.Unmarshal([]byte(state), &retained); err != nil {
						t.Fatal(err)
					}
					if !slices.Equal(retained.Failed, []string{detail}) {
						t.Fatalf("retained failures=%v, want only %q", retained.Failed, detail)
					}
				}
				return issue.ID
			}
		}
		t.Fatalf("no branch warning in state %s", want)
		return ""
	}
	original := check("open", "Build")
	p.statuses = []reviewprovider.CICommitStatus{good, old, other}
	if id := check("open", "OtherCi"); id != original {
		t.Fatalf("second status replaced the warning: got %q want %q", id, original)
	}
	p.statuses = []reviewprovider.CICommitStatus{good, old}
	// The confirmation's same latest record uses provider spelling, but
	// neither that spelling nor the older Build failure is a second context.
	p.confirmationStatuses = []reviewprovider.CICommitStatus{{ID: 2, Context: "BUILD", State: "success"}}
	p.replaceOnActionsRead = p.actionsReads + 3
	if id := check("open", ""); id != original {
		t.Fatalf("repository replacement changed the open warning: got %q want %q", id, original)
	}
	if p.repositoryID != 999 {
		t.Fatal("fixture failed to move same-SHA repository during confirmation")
	}
	p.repositoryID = 0
	if id := check("resolved", ""); id != original {
		t.Fatalf("final green resolved a different warning: got %q want %q", id, original)
	}
}

type lateBranchStatusFixture struct {
	statusRepositoryFixture
	addOnHeadRead int
	lateStatus    reviewprovider.CICommitStatus
}

func (p *lateBranchStatusFixture) BranchHead(ctx context.Context, repo, branch string) (string, error) {
	head, err := p.branchFixture.BranchHead(ctx, repo, branch)
	if p.readHeads == p.addOnHeadRead {
		p.statuses = append(p.statuses, p.lateStatus)
	}
	return head, err
}

func TestWatchedBranchGreenRechecksStatusesAfterEarlierHeadCheck(t *testing.T) {
	for _, lateState := range []string{"pending", "failure"} {
		t.Run(lateState, func(t *testing.T) {
			f := setup(t)
			if _, err := f.store.DB().Exec(`INSERT INTO project_watched_branches VALUES(?, '["develop"]',1,'test','2026-01-01T00:00:00Z')`, f.home); err != nil {
				t.Fatal(err)
			}
			p := &lateBranchStatusFixture{
				statusRepositoryFixture: statusRepositoryFixture{
					branchFixture: branchFixture{head: strings.Repeat("a", 40), statusOnly: true},
					statuses:      []reviewprovider.CICommitStatus{{ID: 1, Context: "build", State: "failure"}},
				},
				lateStatus: reviewprovider.CICommitStatus{ID: 3, Context: "late check", State: lateState},
			}
			m := instancehealth.New(f.store, instancehealth.Config{BranchCI: func(context.Context, string) instancehealth.BranchCIReader { return p }})
			var originalID string
			check := func(want string) {
				t.Helper()
				if err := m.Check(t.Context()); err != nil {
					t.Fatal(err)
				}
				found := false
				for _, issue := range issues(t, f.store) {
					if issue.Kind != "branch_ci_failed" {
						continue
					}
					if originalID == "" && issue.State == "open" {
						originalID = issue.ID
					}
					if issue.State == "open" && (issue.ID != originalID || want != "open") {
						t.Fatalf("unexpected open branch episode %s", issue.ID)
					}
					if issue.ID == originalID && issue.State == want {
						found = true
					}
				}
				if !found {
					t.Fatalf("original branch warning %s not %s", originalID, want)
				}
			}
			check("open")
			p.statuses = []reviewprovider.CICommitStatus{{ID: 2, Context: "build", State: "success"}}
			p.addOnHeadRead = p.readHeads + 3
			check("open")
			if len(p.statuses) != 2 {
				t.Fatal("fixture did not publish late status during the pre-final confirmation head read")
			}
			p.statuses[1] = reviewprovider.CICommitStatus{ID: 4, Context: "late check", State: "success"}
			check("resolved")
		})
	}
}

type rerunDuringRedConfirmationFixture struct {
	branchFixture
	queueDuringStatus bool
	statusReads       int
}

func (p *rerunDuringRedConfirmationFixture) CIResults(ctx context.Context, repo, head string) (reviewprovider.CIResultInventory, error) {
	p.statusReads++
	if p.queueDuringStatus && p.statusReads == 2 {
		p.pending = true
	}
	inv, err := p.branchFixture.CIResults(ctx, repo, head)
	inv.Statuses = []reviewprovider.CICommitStatus{{ID: 1, Context: "external", State: "failure"}}
	return inv, err
}

func TestWatchedBranchRedRechecksAttemptsAfterStatusesAndHead(t *testing.T) {
	for _, during := range []string{"status confirmation", "pre-final confirmation head"} {
		t.Run(during, func(t *testing.T) {
			f := setup(t)
			if _, err := f.store.DB().Exec(`INSERT INTO project_watched_branches VALUES(?, '["develop"]',1,'test','2026-01-01T00:00:00Z')`, f.home); err != nil {
				t.Fatal(err)
			}
			p := &rerunDuringRedConfirmationFixture{
				branchFixture:     branchFixture{head: strings.Repeat("a", 40), red: true},
				queueDuringStatus: during == "status confirmation",
			}
			if !p.queueDuringStatus {
				p.queueOnHeadRead = 3
			}
			m := instancehealth.New(f.store, instancehealth.Config{BranchCI: func(context.Context, string) instancehealth.BranchCIReader { return p }})
			if err := m.Check(t.Context()); err != nil {
				t.Fatal(err)
			}
			if !p.pending {
				t.Fatal("fixture did not queue rerun")
			}
			var raw string
			if err := f.store.DB().QueryRow(`SELECT value FROM metadata WHERE key=?`, "instance_health:branch_ci:"+f.home+" develop").Scan(&raw); err != nil {
				t.Fatal(err)
			}
			var retained struct {
				Failed []string `json:"failed"`
			}
			if err := json.Unmarshal([]byte(raw), &retained); err != nil || !slices.Equal(retained.Failed, []string{"external"}) {
				t.Fatalf("expected only the independently confirmed status failure, got %q: %v", raw, err)
			}
		})
	}
}

type unavailableBranchActionsFixture struct {
	statusRepositoryFixture
	unavailable bool
}

func (p *unavailableBranchActionsFixture) ActionsRunsForHead(ctx context.Context, repo string, id int64, head string) (reviewprovider.ActionsHeadInventory, error) {
	if p.unavailable {
		return reviewprovider.ActionsHeadInventory{}, &reviewprovider.Error{Code: "provider_unavailable", Message: "Fixture Actions read unavailable."}
	}
	return p.branchFixture.ActionsRunsForHead(ctx, repo, id, head)
}

func (p *unavailableBranchActionsFixture) CIResults(ctx context.Context, repo, head string) (reviewprovider.CIResultInventory, error) {
	inv, err := p.statusRepositoryFixture.CIResults(ctx, repo, head)
	if p.unavailable {
		inv.Checks = []reviewprovider.CICheckRun{
			{ID: 9, SuiteID: 10, Name: "unattributed check", Status: "completed", Conclusion: "failure"},
		}
	}
	return inv, err
}

func TestWatchedBranchUnavailableActionsKeepsOnlyConfirmedCommitStatus(t *testing.T) {
	f := setup(t)
	if _, err := f.store.DB().Exec(`INSERT INTO project_watched_branches VALUES(?, '["develop"]',1,'test','2026-01-01T00:00:00Z')`, f.home); err != nil {
		t.Fatal(err)
	}
	failed := reviewprovider.CICommitStatus{ID: 1, Context: "external", State: "failure"}
	passed := reviewprovider.CICommitStatus{ID: 2, Context: "external", State: "success"}
	p := &unavailableBranchActionsFixture{statusRepositoryFixture: statusRepositoryFixture{
		branchFixture: branchFixture{head: strings.Repeat("a", 40), statusOnly: true},
		statuses:      []reviewprovider.CICommitStatus{failed},
	}, unavailable: true}
	m := instancehealth.New(f.store, instancehealth.Config{BranchCI: func(context.Context, string) instancehealth.BranchCIReader { return p }})
	check := func() {
		t.Helper()
		p.statusReads = 0
		if err := m.Check(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	find := func(want string) instancehealth.Issue {
		t.Helper()
		for _, issue := range issues(t, f.store) {
			if issue.Kind == "branch_ci_failed" && issue.Subject == f.home+" develop" && issue.State == want {
				return issue
			}
		}
		return instancehealth.Issue{}
	}

	p.confirmationStatuses = []reviewprovider.CICommitStatus{passed}
	check()
	if find("open").ID != "" {
		t.Fatal("superseded status or unattributed Actions check opened a warning")
	}
	p.confirmationStatuses = nil
	check()
	original := find("open").ID
	var retained string
	if err := f.store.DB().QueryRowContext(t.Context(), `SELECT json_extract(value,'$.failed') FROM metadata WHERE key=?`, "instance_health:branch_ci:"+f.home+" develop").Scan(&retained); err != nil || original == "" || retained != `["external"]` {
		t.Fatalf("expected only confirmed external status: id=%q failures=%q err=%v", original, retained, err)
	}
	p.statuses = []reviewprovider.CICommitStatus{passed}
	check()
	if id := find("open").ID; id != original {
		t.Fatalf("status green with Actions unavailable changed original warning: got %q want %q", id, original)
	}
	p.unavailable = false
	check()
	if id := find("resolved").ID; id != original {
		t.Fatalf("complete green inventory did not resolve original warning: got %q want %q", id, original)
	}
}

func TestWatchedBranchRedConfirmationRetainsEarlierFailureWhenNewStatusIsPending(t *testing.T) {
	f := setup(t)
	if _, err := f.store.DB().Exec(`INSERT INTO project_watched_branches VALUES(?, '["develop"]',1,'test','2026-01-01T00:00:00Z')`, f.home); err != nil {
		t.Fatal(err)
	}
	a := reviewprovider.CICommitStatus{ID: 1, Context: "A", State: "failure"}
	b := reviewprovider.CICommitStatus{ID: 2, Context: "B", State: "failure"}
	p := &statusRepositoryFixture{branchFixture: branchFixture{head: strings.Repeat("a", 40), statusOnly: true}, statuses: []reviewprovider.CICommitStatus{a, b}}
	m := instancehealth.New(f.store, instancehealth.Config{BranchCI: func(context.Context, string) instancehealth.BranchCIReader { return p }})
	check := func(want string) {
		t.Helper()
		p.statusReads = 0
		if err := m.Check(t.Context()); err != nil {
			t.Fatal(err)
		}
		var retained string
		if err := f.store.DB().QueryRowContext(t.Context(), `SELECT json_extract(value,'$.failed') FROM metadata WHERE key=?`, "instance_health:branch_ci:"+f.home+" develop").Scan(&retained); err != nil || retained != want {
			t.Fatalf("retained failures=%q want=%q err=%v", retained, want, err)
		}
	}
	check(`["A","B"]`)
	p.head = strings.Repeat("b", 40)
	p.statuses = []reviewprovider.CICommitStatus{b}
	for _, lateState := range []string{"pending", "failure"} {
		p.confirmationStatuses = []reviewprovider.CICommitStatus{b, {ID: 3, Context: "A", State: lateState}}
		check(`["A","B"]`)
		var detail string
		if err := f.store.DB().QueryRowContext(t.Context(), "SELECT detail FROM instance_health_issues WHERE kind='branch_ci_failed' AND subject=? AND state='open'", f.home+" develop").Scan(&detail); err != nil || !strings.Contains(detail, ": B failed.") {
			t.Fatalf("current warning must name only B: %q, err=%v", detail, err)
		}
	}
	p.confirmationStatuses = nil
	check(`["B"]`)
}

type finalInventoryRerunFixture struct {
	branchFixture
	reads           int
	queueOnFinal    bool
	includeExternal bool
	dropExternal    bool
	statusOnlyAtEnd bool
	fallbackReads   int
}

func (p *finalInventoryRerunFixture) CIResults(ctx context.Context, repo, head string) (reviewprovider.CIResultInventory, error) {
	p.reads++
	inv, err := p.branchFixture.CIResults(ctx, repo, head)
	if p.includeExternal && (!p.dropExternal || p.reads < 4) {
		inv.Statuses = []reviewprovider.CICommitStatus{{ID: 7, Context: "External", State: "failure"}}
	}
	if p.statusOnlyAtEnd && p.reads == 4 {
		return reviewprovider.CIResultInventory{}, &reviewprovider.Error{Code: "provider_unavailable"}
	}
	if p.queueOnFinal && p.reads == 4 {
		p.pending = true
	}
	return inv, err
}

func (p *finalInventoryRerunFixture) CIStatuses(_ context.Context, repo, head string) (reviewprovider.CIResultInventory, error) {
	p.fallbackReads++
	p.pending = true
	return reviewprovider.CIResultInventory{Repository: repo, HeadSHA: head,
		Statuses: []reviewprovider.CICommitStatus{{ID: 7, Context: "External", State: "failure"}}}, nil
}

func TestWatchedBranchFinalStatusInventoryCannotApplySupersededActions(t *testing.T) {
	for _, mode := range []string{"preserve-warning", "only-independent-status", "both-recovered", "late-status-only"} {
		t.Run(mode, func(t *testing.T) {
			f := setup(t)
			if _, err := f.store.DB().Exec(`INSERT INTO project_watched_branches VALUES(?, '["develop"]',1,'test','2026-01-01T00:00:00Z')`, f.home); err != nil {
				t.Fatal(err)
			}
			p := &finalInventoryRerunFixture{branchFixture: branchFixture{head: strings.Repeat("a", 40), red: true}}
			m := instancehealth.New(f.store, instancehealth.Config{BranchCI: func(context.Context, string) instancehealth.BranchCIReader { return p }})
			check := func() {
				t.Helper()
				if err := m.Check(t.Context()); err != nil {
					t.Fatal(err)
				}
			}
			open := func() int {
				t.Helper()
				count := 0
				for _, issue := range issues(t, f.store) {
					if issue.Kind == "branch_ci_failed" && issue.State == "open" {
						count++
					}
				}
				return count
			}
			if mode == "preserve-warning" {
				check()
				if open() != 1 {
					t.Fatal("first confirmed failure did not open a warning")
				}
				p.red = false
			} else {
				p.includeExternal = true
				p.dropExternal = mode == "both-recovered"
				p.statusOnlyAtEnd = mode == "late-status-only"
			}
			p.reads, p.queueOnFinal = 0, true
			check()
			if !p.pending {
				t.Fatal("final CI read did not queue the next attempt")
			}
			if mode == "only-independent-status" || mode == "late-status-only" {
				if mode == "late-status-only" && p.fallbackReads != 1 {
					t.Fatalf("wanted one late fallback read, got %d", p.fallbackReads)
				}
				var raw string
				if err := f.store.DB().QueryRow(`SELECT value FROM metadata WHERE key=?`, "instance_health:branch_ci:"+f.home+" develop").Scan(&raw); err != nil {
					t.Fatal(err)
				}
				var state struct {
					Failed []string `json:"failed"`
				}
				if err := json.Unmarshal([]byte(raw), &state); err != nil || !slices.Equal(state.Failed, []string{"External"}) {
					t.Fatalf("expected only independently confirmed external status: %q %v", raw, err)
				}
			} else if mode == "both-recovered" {
				if open() != 0 {
					t.Fatal("an obsolete Actions result opened a warning")
				}
			} else {
				if open() != 1 {
					t.Fatal("a queued attempt cleared the existing warning")
				}
				p.reads, p.pending, p.queueOnFinal = 0, false, false
				check()
				if open() != 0 {
					t.Fatal("unchanged green did not clear the existing warning")
				}
			}
		})
	}
}
