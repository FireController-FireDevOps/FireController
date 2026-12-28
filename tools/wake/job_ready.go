package main

import (
	"context"
	"errors"
	"net/http"

	"github.com/FireController-FireDevOps/FireController/internal/client"
)

type jobReadyStatusReader interface {
	JobStatus(context.Context, string) (client.JobStatus, error)
}

// recheckJobReady qualifies only distinct, exact job IDs from actionable
// events. A known ready job and an independent uncertain lookup are returned
// separately; a caller may check one ID at a time to checkpoint selectively.
// A missing ID in an old event is not permission to enumerate the project.
func recheckJobReady(ctx context.Context, reader jobReadyStatusReader, worker string, jobIDs []string) (ready bool, uncertain error) {
	seen := make(map[string]bool, len(jobIDs))
	for _, id := range jobIDs {
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		if err := ctx.Err(); err != nil {
			return ready, err
		}
		status, err := reader.JobStatus(ctx, id)
		if err != nil {
			var denied *client.Error
			if errors.As(err, &denied) && denied.Status == http.StatusNotFound && denied.Code == "not_found" {
				continue
			}
			if uncertain == nil {
				uncertain = err
			}
			continue
		}
		if status.ID != id {
			if uncertain == nil {
				uncertain = errors.New("current job status did not match the wake event")
			}
			continue
		}
		ready = ready || status.WorkerID == worker && status.Status == "active"
	}
	return ready, uncertain
}
