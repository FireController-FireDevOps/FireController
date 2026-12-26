package reviewexec

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
)

// openListReader is a stacked repository that can also list its open PRs.
type openListReader struct {
	adaptiveStackReader
	lists   int
	listErr error
	hang    bool
	// edit, when set, changes the list, as if GitHub moved after other reads.
	edit func([]reviewprovider.MergeGatePull) []reviewprovider.MergeGatePull
}

func (r *openListReader) OpenMergeGatePulls(ctx context.Context, _ reviewprovider.Repository) ([]reviewprovider.MergeGatePull, error) {
	r.lists++
	if err := r.wait(ctx); err != nil {
		return nil, err
	}
	if r.hang {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	if r.listErr != nil {
		return nil, r.listErr
	}
	out := []reviewprovider.MergeGatePull{}
	for _, p := range r.pulls {
		if p.State == "open" {
			out = append(out, reviewprovider.MergeGatePull{Number: p.Number, HeadRepositoryID: p.RepositoryID, HeadRef: p.HeadRef, HeadSHA: p.HeadSHA, BaseRef: p.BaseRef, BaseSHA: p.BaseSHA})
		}
	}
	if r.edit != nil {
		out = r.edit(out)
	}
	return out, nil
}

func stackedPulls(size int) ([]int64, map[int64]reviewprovider.Pull) {
	queue, pulls := make([]int64, size), map[int64]reviewprovider.Pull{}
	for i := range queue {
		n := int64(i + 1)
		queue[i] = n
		p := reviewprovider.Pull{Number: n, RepositoryID: 801, State: "open", HeadSHA: fmt.Sprintf("%040x", n), HeadRef: fmt.Sprintf("branch-%d", n), BaseSHA: strings.Repeat("b", 40), BaseRef: "main", ChangedFiles: 1, IsDraft: new(false)}
		if n > 1 {
			p.BaseRef, p.BaseSHA = fmt.Sprintf("branch-%d", n-1), fmt.Sprintf("%040x", n-1)
		}
		pulls[n] = p
	}
	return queue, pulls
}

// Every open stacked PR once cost its own parent lookup, so a pass slowed from
// 3 to 14 seconds as a stack grew from 7 to 20 PRs. GitHub reads must not grow
// with the stack, and a manual pass must fit its budget with a long one.
func TestRunSelectionParentReadsDoNotGrowWithTheStack(t *testing.T) {
	for _, size := range []int{5, 40} {
		t.Run(fmt.Sprint(size), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				queue, pulls := stackedPulls(size)
				f := selectionFixtureWithQueue(t, queue)
				last := int64(size)
				for n := int64(1); n < last; n++ {
					nextReviewClose(t, f, n, "hosted", fmt.Sprintf("close-%d", n))
				}
				revision := int64(1)
				if _, err := f.e.Configure(t.Context(), f.scope(t, attemptProject, f.admin, true), "open-list-config", Configuration{ExpectedRevision: &revision, CapabilityID: "test-capability", Mode: "stacked", Queue: queue, Channels: []string{"cli", "hosted"}}); err != nil {
					t.Fatal(err)
				}
				receipt, _ := selectionEnqueue(t, f, "open-list", "hosted", nil)
				r := selectionRead(t, f, receipt.ID)
				c, err := f.e.configurationRevision(t.Context(), r.ProjectID, r.ConfigurationRevision)
				if err != nil {
					t.Fatal(err)
				}
				for n, p := range pulls {
					f.e.syncedPulls.store(f.e.syncedPulls.generation(801, n), p, time.Now())
				}
				reader := &openListReader{adaptiveStackReader: adaptiveStackReader{actualParentSelectionReader: actualParentSelectionReader{pulls: pulls}, delay: 450 * time.Millisecond}}
				choice, err := f.e.chooseRun(t.Context(), r, 801, c, reader)
				if err != nil || choice.state != "selected" || choice.number != last || len(choice.prefix) != size {
					t.Fatal(choice.state, choice.reason, choice.number, len(choice.prefix), err)
				}
				for _, plan := range choice.prefix {
					if n := plan.Pull.Number; n > 1 && (plan.ParentPullNumber != n-1 || plan.ParentSHA != fmt.Sprintf("%040x", n-1)) {
						t.Fatal("wrong parent", plan)
					}
				}
				// The repository, the list and the chosen PR's own live read.
				if got := reader.boundaries.Load(); got != 3 || reader.lists != 1 {
					t.Fatalf("%d stacked PRs took %d GitHub reads, %d of them lists; want 3 and 1", size, got, reader.lists)
				}
				t.Logf("%d stacked PRs: %d reads, %s of source time", size, reader.boundaries.Load(), choice.sourceElapsed)
			})
		})
	}
}

// The list may only answer what it proves. Everything else keeps the parent's
// own read, and a branch shared by two PRs stays refused.
func TestListedParentLeavesDoubtToTheParentsOwnRead(t *testing.T) {
	type list = []reviewprovider.MergeGatePull
	change := func(edit func(*reviewprovider.MergeGatePull)) func(list) list {
		return func(pulls list) list {
			for i := range pulls {
				if pulls[i].Number == 1 {
					edit(&pulls[i])
				}
			}
			return pulls
		}
	}
	moved := strings.Repeat("9", 40)
	for name, test := range map[string]struct {
		edit      func(list) list
		listErr   error
		unread    bool
		number    int64
		ambiguous bool
		ownRead   bool
	}{
		"listed":           {number: 1},
		"head moved":       {edit: change(func(p *reviewprovider.MergeGatePull) { p.HeadSHA = moved }), number: 1, ownRead: true},
		"base moved":       {edit: change(func(p *reviewprovider.MergeGatePull) { p.BaseSHA = moved }), number: 1, ownRead: true},
		"retargeted":       {edit: change(func(p *reviewprovider.MergeGatePull) { p.BaseRef = "other" }), number: 1, ownRead: true},
		"details not read": {unread: true, number: 1, ownRead: true},
		"list refused":     {listErr: errors.New("more than one page"), number: 1, ownRead: true},
		"none open":        {edit: func(list) list { return list{} }},
		"a fork's branch":  {edit: change(func(p *reviewprovider.MergeGatePull) { p.HeadRepositoryID = 999 })},
		"two PRs": {edit: func(pulls list) list {
			for _, p := range pulls {
				if p.Number == 1 {
					p.Number = 7
					return append(pulls, p)
				}
			}
			return pulls
		}, ambiguous: true},
	} {
		t.Run(name, func(t *testing.T) {
			_, pulls := stackedPulls(2)
			reader := &openListReader{adaptiveStackReader: adaptiveStackReader{actualParentSelectionReader: actualParentSelectionReader{pulls: pulls}}, edit: test.edit, listErr: test.listErr}
			reads := &runReads{reader: reader, fromSync: map[int64]bool{}, pulls: map[string]map[int64]reviewprovider.Pull{},
				repos: map[int64]reviewprovider.Repository{801: {ID: 801, FullName: "owner/repo", DefaultBranch: "main"}},
				synced: func(_, n int64) (reviewprovider.Pull, bool) {
					p, ok := pulls[n]
					return p, ok && !test.unread
				}}
			got, err := reads.ParentPull(t.Context(), "owner/repo", "branch-1")
			if errors.Is(err, reviewprovider.ErrParentAmbiguous) != test.ambiguous || err != nil && !test.ambiguous || got.Number != test.number {
				t.Fatal(got.Number, err)
			}
			ownRead := false
			for _, call := range reader.calls {
				ownRead = ownRead || strings.HasPrefix(call, "parent:")
			}
			if ownRead != test.ownRead {
				t.Fatal("own read:", ownRead, reader.calls)
			}
			// A parent known from an earlier read is still checked live if chosen.
			if name == "listed" && !reads.fromSync[1] {
				t.Fatal("a listed parent lost its need for a live read")
			}
		})
	}
}

// A list that never answers must leave a manual pass time to find parents one
// by one.
func TestListedParentSurvivesAHangingList(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		_, pulls := stackedPulls(2)
		reader := &openListReader{adaptiveStackReader: adaptiveStackReader{actualParentSelectionReader: actualParentSelectionReader{pulls: pulls}}, hang: true}
		reads := &runReads{reader: reader, fromSync: map[int64]bool{}, pulls: map[string]map[int64]reviewprovider.Pull{},
			repos: map[int64]reviewprovider.Repository{801: {ID: 801, FullName: "owner/repo", DefaultBranch: "main"}}}
		budget := runSourceBudget{remaining: defaultSelectionBudgets.manual.source, perRead: defaultSelectionBudgets.manual.perRead}
		err := budget.read(t.Context(), func(ctx context.Context) error {
			parent, err := reads.ParentPull(ctx, "owner/repo", "branch-1")
			if parent.Number != 1 {
				t.Error("parent not found", parent.Number)
			}
			return err
		})
		if err != nil || reader.lists != 1 || budget.remaining < 10*time.Second {
			t.Fatal(err, reader.lists, budget.remaining)
		}
	})
}
