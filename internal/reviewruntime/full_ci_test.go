package reviewruntime

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/FireController-FireDevOps/FireController/internal/reviewexec"
	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
)

type fullCIFake struct {
	state    string
	desc     string
	merge    string
	started  bool
	err      error
	rerunErr error
	calls    []string
}

func (f *fullCIFake) Repository(context.Context, int64) (reviewprovider.Repository, error) {
	return reviewprovider.Repository{ID: 1, FullName: "owner/repo"}, nil
}
func (f *fullCIFake) LatestCommitStatus(_ context.Context, repo, sha, status string) (reviewprovider.CommitStatus, error) {
	f.calls = append(f.calls, "status "+status)
	return reviewprovider.CommitStatus{State: f.state, Description: f.desc, Context: status}, nil
}
func (f *fullCIFake) PullTestMerge(context.Context, string, int64) (string, error) {
	f.calls = append(f.calls, "merge")
	return f.merge, nil
}
func (f *fullCIFake) AddPullLabel(_ context.Context, _ string, n int64, label string) error {
	f.calls = append(f.calls, "label+ "+label)
	return f.err
}
func (f *fullCIFake) RemovePullLabel(_ context.Context, _ string, n int64, label string) error {
	f.calls = append(f.calls, "label- "+label)
	return f.err
}
func (f *fullCIFake) RerunFullCI(_ context.Context, _, workflow string, n int64, head string, status reviewprovider.CommitStatus) (bool, error) {
	f.calls = append(f.calls, "rerun "+workflow+" "+status.Context)
	return f.started, f.rerunErr
}

func TestFullCIRunner(t *testing.T) {
	head := strings.Repeat("a", 40)
	merge, older := strings.Repeat("c", 40), strings.Repeat("d", 40)
	target := reviewexec.FullCITarget{RepositoryID: 1, PullNumber: 7, Head: head, Workflow: "ci.yml", Label: "full-ci", Status: "Full CI"}
	for _, test := range []struct {
		name          string
		state, desc   string
		merge         string
		started       bool
		closed, rerun bool
		labelled      bool
		stack         bool
		err           error
		want          string
		calls         []string
	}{
		{name: "closed and pending starts", state: "pending", started: true, closed: true, rerun: true, want: "started",
			calls: []string{"status Full CI", "label+ full-ci", "rerun ci.yml Full CI"}},
		{name: "run still going waits", state: "pending", closed: true, rerun: true, want: "waiting",
			calls: []string{"status Full CI", "label+ full-ci", "rerun ci.yml Full CI"}},
		{name: "already started only waits", state: "pending", closed: true, want: "waiting",
			calls: []string{"status Full CI", "label+ full-ci"}},
		{name: "reported removes label", state: "success", closed: true, labelled: true, want: "unlabelled",
			calls: []string{"status Full CI", "label- full-ci"}},
		{name: "reopened removes label", state: "pending", labelled: true, want: "unlabelled",
			calls: []string{"status Full CI", "label- full-ci"}},
		{name: "full run already reported", state: "failure", closed: true, rerun: true, want: "not_pending",
			calls: []string{"status Full CI"}},
		{name: "status for the current merge counts", state: "success", desc: "Full checks passed on merge " + merge + ".", merge: merge, closed: true, rerun: true,
			want: "not_pending", calls: []string{"status Full CI", "merge"}},
		{name: "status for an older merge is stale", state: "success", desc: "Full checks passed on merge " + older + ".", merge: merge, closed: true, rerun: true, labelled: true,
			want: "stale_merge", calls: []string{"status Full CI", "merge", "label- full-ci"}},
		{name: "no current merge keeps the status", state: "failure", desc: "Full checks did not pass on merge " + older + ".", closed: true, rerun: true,
			want: "not_pending", calls: []string{"status Full CI", "merge"}},
		{name: "pending status is never stale", state: "pending", desc: "Quick checks only on merge " + older + ".", merge: merge, closed: true, started: true, rerun: true,
			want: "started", calls: []string{"status Full CI", "label+ full-ci", "rerun ci.yml Full CI"}},
		{name: "deep in its stack waits for its place", state: "pending", closed: true, rerun: true, stack: true, want: "stack_waiting",
			calls: []string{"status Full CI"}},
		{name: "deep but already reported", state: "success", closed: true, rerun: true, stack: true, want: "not_pending",
			calls: []string{"status Full CI"}},
		{name: "no status", closed: true, rerun: true, want: "no_status", calls: []string{"status Full CI"}},
		{name: "refused label is an error", state: "pending", closed: true, rerun: true, err: errors.New("refused"),
			calls: []string{"status Full CI", "label+ full-ci"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			fake := &fullCIFake{state: test.state, desc: test.desc, merge: test.merge, started: test.started, err: test.err}
			tt := target
			tt.ReviewsClosed, tt.Rerun, tt.Labelled, tt.StackWaiting = test.closed, test.rerun, test.labelled, test.stack
			got, err := NewFullCIRunner(fake)(t.Context(), tt)
			if (err != nil) != (test.err != nil) || got.Outcome != test.want || !slices.Equal(fake.calls, test.calls) {
				t.Fatalf("got %+v %v, calls %v", got, err, fake.calls)
			}
		})
	}
}

func TestFullCIRerunRefusalPreservesSuccessfulLabel(t *testing.T) {
	fake := &fullCIFake{state: "pending", rerunErr: errors.New("refused")}
	result, err := NewFullCIRunner(fake)(t.Context(), reviewexec.FullCITarget{ReviewsClosed: true, Rerun: true})
	if !errors.Is(err, fake.rerunErr) || result.Outcome != "waiting" {
		t.Fatalf("lost partial success: %+v %v", result, err)
	}
}

func TestFullCIRunnerMissingRunIsNotAProviderFailure(t *testing.T) {
	fake := &fullCIFake{state: "pending", rerunErr: reviewprovider.ErrNoFullCIRun}
	got, err := NewFullCIRunner(fake)(t.Context(), reviewexec.FullCITarget{ReviewsClosed: true, Rerun: true})
	if err != nil || got.Outcome != "no_run" || got.State != "pending" {
		t.Fatal(got, err)
	}
}
