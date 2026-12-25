package main

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"

	"github.com/FireController-FireDevOps/FireController/internal/core"

	"github.com/FireController-FireDevOps/FireController/internal/instancehealth"
	"github.com/FireController-FireDevOps/FireController/internal/reviewexec"
	"github.com/FireController-FireDevOps/FireController/internal/reviewprovider"
)

var _ instancehealth.BranchCIReader = (*reviewprovider.GitHub)(nil)

func branchCIReaders(execution *reviewexec.Engine, drivers map[string]reviewexec.Driver) func(context.Context, string) instancehealth.BranchCIReader {
	return func(ctx context.Context, project string) instancehealth.BranchCIReader {
		binding, err := execution.ReadBranchCIBinding(ctx, project)
		if err != nil {
			var failure *core.Error
			code := "other"
			if errors.As(err, &failure) {
				code = failure.Code
			}
			// The monitor memoizes this factory per project per poll. A local
			// lookup error retains its existing warnings and does not stop peers.
			if code != "reviews_unconfigured" && code != "actions_diagnostic_unavailable" && ctx.Err() == nil {
				slog.WarnContext(ctx, "Watched branch CI binding could not be read", "project", project, "code", code)
			}
			return nil
		}
		driver, ok := drivers[binding.CapabilityID].(sourceReaderProvider)
		if !ok {
			return nil
		}
		reader, ok := driver.SourceReader().(instancehealth.BranchCIReader)
		if !ok {
			return nil
		}
		return boundBranchCIReader{reader, execution, binding}
	}
}

type boundBranchCIReader struct {
	instancehealth.BranchCIReader
	execution *reviewexec.Engine
	binding   reviewexec.BranchCIBinding
}

func (r boundBranchCIReader) BranchBindingCurrent(ctx context.Context, tx *sql.Tx, project string) (bool, error) {
	return r.execution.BranchCIBindingCurrent(ctx, tx, project, r.binding)
}

func (r boundBranchCIReader) BranchSourceAuthority() (string, int64) {
	return r.binding.CapabilityID, r.binding.Revision
}

func (r boundBranchCIReader) ObserveActionsRunAttempt(ctx context.Context, repository string, repositoryID, runID, attempt int64) (reviewprovider.ActionsRunObservation, error) {
	observer, ok := r.BranchCIReader.(interface {
		ObserveActionsRunAttempt(context.Context, string, int64, int64, int64) (reviewprovider.ActionsRunObservation, error)
	})
	if !ok {
		return reviewprovider.ActionsRunObservation{}, errors.New("branch source has no exact attempt reader")
	}
	return observer.ObserveActionsRunAttempt(ctx, repository, repositoryID, runID, attempt)
}

func (r boundBranchCIReader) CIStatuses(ctx context.Context, repository, head string) (reviewprovider.CIResultInventory, error) {
	source, ok := r.BranchCIReader.(interface {
		CIStatuses(context.Context, string, string) (reviewprovider.CIResultInventory, error)
	})
	if !ok {
		return reviewprovider.CIResultInventory{}, errors.New("branch source has no status-only reader")
	}
	return source.CIStatuses(ctx, repository, head)
}
