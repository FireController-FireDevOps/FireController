package client

import (
	"context"
	"net/http"
	"net/url"
	"strconv"
	"time"
)

// JobChange is one What changed entry, written with a job's shareable summary.
type JobChange struct {
	JobID                   string `json:"job_id"`
	Title                   string `json:"title"`
	Body                    string `json:"body"`
	At                      string `json:"at"`
	AtIsLatestPossibleStart bool   `json:"at_is_latest_possible_start,omitempty"`
}

type JobChanges struct {
	ProjectID string      `json:"project_id"`
	Days      int         `json:"days"`
	Items     []JobChange `json:"items"`
	Truncated bool        `json:"truncated,omitempty"`
}

// JobChanges lists the What changed page, newest first. Zero days uses the
// page's own default.
func (c *Client) JobChanges(ctx context.Context, days int) (JobChanges, error) {
	if days < 0 || days > 30 {
		return JobChanges{}, validation()
	}
	query := url.Values{}
	if days != 0 {
		query.Set("days", strconv.Itoa(days))
	}
	var out JobChanges
	if err := c.requestBounded(ctx, http.MethodGet, c.projectPath("changes"), query, true, "", nil, http.StatusOK, false, &out, 5<<20, decodeReviewResponse); err != nil {
		return JobChanges{}, err
	}
	if out.ProjectID != c.identity.ProjectID || out.Days < 1 || out.Days > 30 || (days == 0 && out.Days != 14) || days != 0 && out.Days != days || out.Items == nil || len(out.Items) > 300 || out.Truncated && len(out.Items) != 300 {
		return JobChanges{}, invalidResponse()
	}
	var previous time.Time
	for _, item := range out.Items {
		at, err := time.Parse(time.RFC3339Nano, item.At)
		if !validID(item.JobID) || !validTimestamp(item.At) || err != nil || !previous.IsZero() && at.After(previous) || item.Title == "" || !validSummaryText(item.Title, item.Body) {
			return JobChanges{}, invalidResponse()
		}
		previous = at
	}
	return out, nil
}
