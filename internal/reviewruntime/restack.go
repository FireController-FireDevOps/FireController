package reviewruntime

import (
	"context"
	"fmt"
	"strconv"
	"time"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/instancehealth"
	"github.com/FireController-FireDevOps/FireController/internal/reviewexec"
	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
	"github.com/FireController-FireDevOps/FireController/internal/reviewworkspace"
)

// NewRestacker restacks with one capability's GitHub credential and review
// workspace. Only a same-repository, open PR whose head is still the held one
// is touched. A moved parent's current head is merged into the PR; a merged
// parent's base branch tip is merged in and the PR is retargeted there just
// before the push, so the push runs CI against the new base. Nothing is
// pushed or retargeted on a conflict.
func NewRestacker(provider *reviewprovider.GitHub, manager *reviewworkspace.Manager, token string) reviewexec.Restacker {
	return func(ctx context.Context, t reviewexec.RestackTarget) (reviewexec.RestackOutcome, error) {
		repo, err := provider.Repository(ctx, t.RepositoryID)
		if err != nil {
			return reviewexec.RestackOutcome{}, err
		}
		pull, err := provider.Pull(ctx, repo.FullName, t.PullNumber)
		if err != nil {
			return reviewexec.RestackOutcome{}, err
		}
		if pull.State != "open" || pull.HeadSHA != t.Head || pull.HeadRepositoryID != repo.ID || pull.HeadRef == "" || pull.BaseRef == repo.DefaultBranch {
			return reviewexec.RestackOutcome{Outcome: "skipped"}, nil
		}
		var outcome reviewexec.RestackOutcome
		var retarget string
		parent, found, err := restackParent(ctx, provider, repo.FullName, pull.BaseRef)
		if err != nil {
			return reviewexec.RestackOutcome{}, err
		}
		if !found {
			return reviewexec.RestackOutcome{Outcome: "skipped"}, nil
		}
		outcome.Parent, outcome.NewBase = parent.Number, parent.HeadSHA
		if parent.Merged {
			target, err := provider.BranchHead(ctx, repo.FullName, parent.BaseRef)
			if err != nil {
				return reviewexec.RestackOutcome{}, err
			}
			outcome.NewBase = target
			retarget = parent.BaseRef
		}
		if outcome.NewBase == pull.BaseSHA && retarget == "" {
			return reviewexec.RestackOutcome{Outcome: "skipped"}, nil
		}
		// Retarget after admission and before the push, so the push's
		// synchronize event runs CI against the new base. Retargeting after
		// the push left the new comparison with no CI run at all: a base
		// change alone starts none.
		beforePush := t.BeforePush
		var retargetErr error
		if retarget != "" {
			beforePush = retargetBeforePush(t.BeforePush, func(ctx context.Context) error {
				if _, err := provider.RetargetPull(ctx, repo.FullName, pull.Number, retarget); err != nil {
					return err
				}
				outcome.Retargeted = retarget
				return nil
			}, &retargetErr)
		}
		result, err := manager.Restack(ctx, token, reviewworkspace.RestackRequest{RepositoryID: repo.ID, Repository: repo.FullName, Branch: pull.HeadRef, Head: pull.HeadSHA, NewBase: outcome.NewBase, QuietFor: 15 * time.Minute, BeforePush: beforePush})
		if retargetErr != nil {
			return reviewexec.RestackOutcome{}, retargetErr
		}
		if err != nil {
			return reviewexec.RestackOutcome{}, err
		}
		outcome.Outcome, outcome.NewHead, outcome.Conflicts = result.Outcome, result.NewHead, result.Conflicts
		return outcome, nil
	}
}

type restackParentReader interface {
	reviewexec.ParentReader
	MergedParentPull(context.Context, string, string) (reviewprovider.Pull, bool, error)
}

// Only a successful empty inventory rules out an open parent. A branch
// can have a previous merged PR even while a new parent is open.
func restackParent(ctx context.Context, provider restackParentReader, repository, branch string) (reviewprovider.Pull, bool, error) {
	parent, err := provider.ParentPull(ctx, repository, branch)
	if err != nil {
		return reviewprovider.Pull{}, false, err
	}
	if parent.Number != 0 {
		return parent, parent.State == "open" && !parent.Merged && parent.HeadRef == branch, nil
	}
	return provider.MergedParentPull(ctx, repository, branch)
}

// retargetBeforePush runs the retarget only once the restack is admitted, and
// refuses the push when the retarget fails, recording that error in failed.
func retargetBeforePush(admit func(context.Context) bool, retarget func(context.Context) error, failed *error) func(context.Context) bool {
	return func(ctx context.Context) bool {
		if admit != nil && !admit(ctx) {
			return false
		}
		if *failed = retarget(ctx); *failed != nil {
			return false
		}
		return true
	}
}

// NewRestackPermission checks the capability credential's push permission
// and opens a controller fault when GitHub says it cannot push, since every
// restack of that repository would then fail.
func NewRestackPermission(store *core.Store, provider *reviewprovider.GitHub, capabilityID string) reviewexec.RestackPermission {
	return func(ctx context.Context, repositoryID int64) (bool, error) {
		name, allowed, err := provider.RepositoryPushAllowed(ctx, repositoryID)
		if err != nil || allowed {
			return allowed, err
		}
		detail := fmt.Sprintf("Auto-restack cannot push to %s: GitHub reports no push permission for capability %s's credential. Stacked PRs there are not restacked until the credential can push (contents: write) and FireController restarts.", name, capabilityID)
		if err := instancehealth.ObserveControllerFault(ctx, store, fmt.Sprintf("restack_push_denied/%d", repositoryID), detail); err != nil {
			return false, err
		}
		return false, nil
	}
}

// NewIntegrator merges an open, same-repository PR's head into the project's
// integration branch with one capability's credential, when the branch does
// not already contain it, its stacked parent's base commit is already in the
// branch, and the head's own CI is green (IntegrationHeadCI).
// The push carries a lease on the tip that was read,
// so a branch that moved meanwhile is never overwritten.
//
// With a ReportWorkflow it then starts that workflow on the branch for the
// PR, unless the head was just merged (the branch push starts it) or the PR
// is not eligible. A start that fails is reported, never an error.
func NewIntegrator(provider *reviewprovider.GitHub, manager *reviewworkspace.Manager, token string) reviewexec.Integrator {
	return func(ctx context.Context, t reviewexec.IntegrationTarget) (reviewexec.IntegrationOutcome, error) {
		repo, err := provider.Repository(ctx, t.RepositoryID)
		if err != nil {
			return reviewexec.IntegrationOutcome{}, err
		}
		outcome, err := integrate(ctx, provider, manager, token, repo, t)
		switch {
		case err != nil || t.ReportWorkflow == "":
		case outcome.Outcome == "pushed" || outcome.Outcome == "skipped" || outcome.Outcome == "unchanged" || outcome.Outcome == "disabled":
		default:
			inputs := map[string]string{"pull": strconv.FormatInt(t.PullNumber, 10)}
			if derr := provider.DispatchWorkflow(ctx, repo.FullName, t.ReportWorkflow, t.Branch, inputs); derr != nil {
				outcome.ReportError = derr.Error()
			}
		}
		return outcome, err
	}
}

func integrate(ctx context.Context, provider *reviewprovider.GitHub, manager *reviewworkspace.Manager, token string, repo reviewprovider.Repository, t reviewexec.IntegrationTarget) (reviewexec.IntegrationOutcome, error) {
	pull, err := provider.Pull(ctx, repo.FullName, t.PullNumber)
	if err != nil {
		return reviewexec.IntegrationOutcome{}, err
	}
	if pull.State != "open" || pull.HeadSHA != t.Head || pull.HeadRepositoryID != repo.ID || pull.HeadRef == t.Branch || pull.BaseRef == t.Branch {
		return reviewexec.IntegrationOutcome{Outcome: "skipped"}, nil
	}
	tip, err := provider.BranchHead(ctx, repo.FullName, t.Branch)
	if err != nil {
		return reviewexec.IntegrationOutcome{}, err
	}
	if tip == t.UnchangedTip {
		return reviewexec.IntegrationOutcome{Outcome: "unchanged", Tip: tip}, nil
	}
	contained, err := provider.ContainsCommit(ctx, repo.FullName, pull.HeadSHA, tip)
	if err != nil {
		return reviewexec.IntegrationOutcome{}, err
	}
	if contained {
		return reviewexec.IntegrationOutcome{Outcome: "contained", Tip: tip}, nil
	}
	// A stacked head carries its parent's commits. Take the parent first,
	// so the parent's own CI gate applies and one conflict in the parent
	// is reported once, on the parent, not again on every descendant.
	if pull.BaseRef != repo.DefaultBranch {
		parentIn, err := provider.ContainsCommit(ctx, repo.FullName, pull.BaseSHA, tip)
		if err != nil {
			return reviewexec.IntegrationOutcome{}, err
		}
		if !parentIn {
			return reviewexec.IntegrationOutcome{Outcome: "parent_pending", Tip: tip}, nil
		}
	}
	inventory, err := provider.ActionsRunsForComparison(ctx, reviewprovider.CITarget{Repository: repo.FullName, RepositoryID: repo.ID, PullNumber: t.PullNumber, HeadSHA: pull.HeadSHA, BaseSHA: pull.BaseSHA}, pull.HeadSHA)
	if err != nil {
		return reviewexec.IntegrationOutcome{}, err
	}
	if ci := reviewexec.IntegrationHeadCI(inventory.Runs); ci != "green" {
		return reviewexec.IntegrationOutcome{Outcome: "ci_" + ci, Tip: tip}, nil
	}
	message := fmt.Sprintf("Merge PR #%d head %s into %s", pull.Number, pull.HeadSHA, t.Branch)
	result, err := manager.Restack(ctx, token, reviewworkspace.RestackRequest{RepositoryID: repo.ID, Repository: repo.FullName, Branch: t.Branch, Head: tip, NewBase: pull.HeadSHA, BeforePush: t.BeforePush, Message: message, ContainedTrailer: reviewexec.IntegrationContainedTrailer})
	if err != nil {
		return reviewexec.IntegrationOutcome{}, err
	}
	return reviewexec.IntegrationOutcome{Outcome: result.Outcome, Tip: tip, NewTip: result.NewHead, Conflicts: result.Conflicts, Contained: result.Contained}, nil
}
