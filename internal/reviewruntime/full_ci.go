package reviewruntime

import (
	"context"
	"errors"

	"github.com/FireController-FireDevOps/FireController/internal/reviewexec"
	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
)

// fullCIProvider is the GitHub surface the full-CI runner uses.
type fullCIProvider interface {
	Repository(context.Context, int64) (reviewprovider.Repository, error)
	LatestCommitStatus(ctx context.Context, repository, sha, statusContext string) (reviewprovider.CommitStatus, error)
	PullTestMerge(ctx context.Context, repository string, number int64) (string, error)
	AddPullLabel(ctx context.Context, repository string, number int64, label string) error
	RemovePullLabel(ctx context.Context, repository string, number int64, label string) error
	RerunFullCI(ctx context.Context, repository, workflow string, number int64, head string, status reviewprovider.CommitStatus) (bool, error)
}

// NewFullCIRunner starts a PR head's full CI once its reviews close: while
// the head's full-CI status is pending it adds the label, then reruns the
// run that reported pending on this head and base. Once the status is
// no longer pending, or the reviews reopen, it takes the label off a PR it
// labelled. A finished status whose description names another test merge
// ("merge <SHA>") than the PR's current one is stale: the base moved without
// a new head, and a rerun would only repeat the old merge, so it is reported
// as stale_merge. A pending head deeper in its stack than the project allows
// is reported as stack_waiting and left alone. See docs/review-source.md#full-ci-on-review-close.
func NewFullCIRunner(provider fullCIProvider) reviewexec.FullCIRunner {
	return func(ctx context.Context, t reviewexec.FullCITarget) (reviewexec.FullCIOutcome, error) {
		repo, err := provider.Repository(ctx, t.RepositoryID)
		if err != nil {
			return reviewexec.FullCIOutcome{}, err
		}
		status, err := provider.LatestCommitStatus(ctx, repo.FullName, t.Head, t.Status)
		if err != nil {
			return reviewexec.FullCIOutcome{}, err
		}
		state := status.State
		if named := status.TestMerge(); named != "" && state != "" && state != "pending" {
			current, err := provider.PullTestMerge(ctx, repo.FullName, t.PullNumber)
			if err != nil {
				return reviewexec.FullCIOutcome{}, err
			}
			if current != "" && current != named {
				if t.Labelled {
					if err := provider.RemovePullLabel(ctx, repo.FullName, t.PullNumber, t.Label); err != nil {
						return reviewexec.FullCIOutcome{}, err
					}
				}
				return reviewexec.FullCIOutcome{Outcome: "stale_merge", State: state}, nil
			}
		}
		if state == "pending" && t.ReviewsClosed && t.StackWaiting {
			return reviewexec.FullCIOutcome{Outcome: "stack_waiting", State: state}, nil
		}
		if state == "pending" && t.ReviewsClosed {
			if err := provider.AddPullLabel(ctx, repo.FullName, t.PullNumber, t.Label); err != nil {
				return reviewexec.FullCIOutcome{}, err
			}
			if !t.Rerun {
				return reviewexec.FullCIOutcome{Outcome: "waiting", State: state}, nil
			}
			started, err := provider.RerunFullCI(ctx, repo.FullName, t.Workflow, t.PullNumber, t.Head, status)
			if errors.Is(err, reviewprovider.ErrNoFullCIRun) {
				return reviewexec.FullCIOutcome{Outcome: "no_run", State: state}, nil
			}
			if err != nil {
				// The label was added successfully. Keep that fact for
				// cleanup even when GitHub refused the rerun.
				return reviewexec.FullCIOutcome{Outcome: "waiting", State: state}, err
			}
			if started {
				return reviewexec.FullCIOutcome{Outcome: "started", State: state}, nil
			}
			return reviewexec.FullCIOutcome{Outcome: "waiting", State: state}, nil
		}
		if t.Labelled {
			if err := provider.RemovePullLabel(ctx, repo.FullName, t.PullNumber, t.Label); err != nil {
				return reviewexec.FullCIOutcome{}, err
			}
			return reviewexec.FullCIOutcome{Outcome: "unlabelled", State: state}, nil
		}
		if state == "" {
			return reviewexec.FullCIOutcome{Outcome: "no_status"}, nil
		}
		return reviewexec.FullCIOutcome{Outcome: "not_pending", State: state}, nil
	}
}
