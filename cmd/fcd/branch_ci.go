package main

import (
	"context"

	"github.com/benhook1013/FireController/internal/instancehealth"
	"github.com/benhook1013/FireController/internal/reviewexec"
	"github.com/benhook1013/FireController/internal/reviewprovider"
)

var _ instancehealth.BranchCIReader = (*reviewprovider.GitHub)(nil)

func branchCIReaders(execution *reviewexec.Engine, drivers map[string]reviewexec.Driver) func(context.Context, string) instancehealth.BranchCIReader {
	return func(ctx context.Context, project string) instancehealth.BranchCIReader {
		capability, err := execution.BranchCICapability(ctx, project)
		if err != nil {
			return nil
		}
		driver, ok := drivers[capability].(sourceReaderProvider)
		if !ok {
			return nil
		}
		reader, _ := driver.SourceReader().(instancehealth.BranchCIReader)
		return reader
	}
}
