package client

import (
	"context"
	"encoding/json"
	"net/url"

	"github.com/FireController-FireDevOps/FireController/internal/jobblocker"
	"github.com/FireController-FireDevOps/FireController/internal/strictjson"
)

// JobWaitView includes the current job and its typed live waits in one read.
type JobWaitView struct {
	Job
	Blockers []jobblocker.Entry `json:"blockers"`
}

func (c *Client) JobWithBlockers(ctx context.Context, id string) (JobWaitView, error) {
	if !validID(id) {
		return JobWaitView{}, validation()
	}
	var value JobWaitView
	if err := c.requestBounded(ctx, "GET", c.projectPath("jobs", id), url.Values{"include_blockers": {"true"}}, true, "", nil, 200, false, &value, 2<<20, decodeJobWaitView); err != nil {
		return JobWaitView{}, err
	}
	if value.ID != id || !c.validJob(value.Job) || value.Blockers == nil || len(value.Blockers) > jobblocker.MaxReadableEntries {
		return JobWaitView{}, invalidResponse()
	}
	seen := make(map[string]bool, len(value.Blockers))
	for _, entry := range value.Blockers {
		if !entry.Valid() || seen[entry.ID] || entry.JobID == id {
			return JobWaitView{}, invalidResponse()
		}
		seen[entry.ID] = true
	}
	return value, nil
}

func decodeJobWaitView(data []byte, dst any) error {
	var fields map[string]json.RawMessage
	if err := strictjson.Decode(data, &fields); err != nil {
		return err
	}
	waits, ok := fields["blockers"]
	if !ok {
		return strictjson.ErrSyntax
	}
	delete(fields, "blockers")
	encoded, err := json.Marshal(fields)
	if err != nil {
		return err
	}
	value := dst.(*JobWaitView)
	if err := decodeResponse(encoded, &value.Job); err != nil {
		return err
	}
	return decodeResponse(waits, &value.Blockers)
}
