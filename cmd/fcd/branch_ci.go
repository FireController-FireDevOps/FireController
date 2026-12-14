package main

import (
	"context"
	"database/sql"
	"errors"

	"github.com/benhook1013/FireController/internal/instancehealth"
	"github.com/benhook1013/FireController/internal/reviewexec"
	"github.com/benhook1013/FireController/internal/reviewprovider"
)

var _ instancehealth.BranchCIReader = (*reviewprovider.GitHub)(nil)

func branchCIReaders(execution *reviewexec.Engine, drivers map[string]reviewexec.Driver) func(context.Context, string) instancehealth.BranchCIReader {
	return func(ctx context.Context, project string) instancehealth.BranchCIReader {
		binding, err := execution.ReadBranchCIBinding(ctx, project)
		if err != nil {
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
