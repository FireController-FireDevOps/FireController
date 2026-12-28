package client

import (
	"context"
	"net/http"
)

// JobLogEntry is one dated entry in a job's history; see docs/job-history.md.
type JobLogEntry struct {
	ID        string   `json:"id"`
	Kind      string   `json:"kind"`
	CreatedAt string   `json:"created_at"`
	WorkerID  string   `json:"worker_id"`
	UserName  string   `json:"user_name"`
	Body      string   `json:"body"`
	Detail    string   `json:"detail"`
	Evidence  []string `json:"evidence"`
	Truncated bool     `json:"truncated"`
}

// JobLog reads one page of a job's history, newest first.
func (c *Client) JobLog(ctx context.Context, id string, options PageOptions) (Page[JobLogEntry], error) {
	if options.Limit == 0 {
		options.Limit = 20
	}
	query, err := pageQuery(options)
	if err != nil || !validID(id) {
		return Page[JobLogEntry]{}, validation()
	}
	var page Page[JobLogEntry]
	if err = c.requestBounded(ctx, http.MethodGet, c.projectPath("jobs", id, "log"), query, true, "", nil, 200, false, &page, 4<<20, decodeResponse); err != nil {
		return Page[JobLogEntry]{}, err
	}
	if !validPage(page, options) {
		return Page[JobLogEntry]{}, invalidResponse()
	}
	for _, v := range page.Items {
		if v.ID == "" || v.Kind == "" || v.WorkerID != "" && !validID(v.WorkerID) || v.Evidence == nil || !validJobProgressTime(v.CreatedAt) {
			return Page[JobLogEntry]{}, invalidResponse()
		}
	}
	return page, nil
}
