package client

import (
	"context"
	"strings"
)

// WorkerInbox is one worker with what waits for it.
type WorkerInbox struct {
	WorkerID string `json:"worker_id"`
	Name     string `json:"name"`
	// Roles are the project roles the worker holds.
	Roles   []string `json:"roles"`
	Retired bool     `json:"retired,omitempty"`
	// Questions and Messages come from agents and people. Notices are
	// FireController's own.
	Questions int `json:"questions"`
	Messages  int `json:"messages"`
	Notices   int `json:"notices"`
	// WaitingSince is when the oldest open question came, or else the oldest message.
	WaitingSince string `json:"waiting_since,omitempty"`
	ActiveJobs   int    `json:"active_jobs"`
	// JobsMovedAt is when an active job last changed.
	JobsMovedAt string `json:"jobs_moved_at,omitempty"`
}

type WorkerInboxes struct {
	ProjectID string `json:"project_id"`
	// PeopleID sends the messages people write on the website.
	PeopleID string        `json:"people_id"`
	Items    []WorkerInbox `json:"items"`
}

// WorkerInboxes reads every worker with what waits for it, the longest open
// question first, as the website's Workers page lists them.
func (c *Client) WorkerInboxes(ctx context.Context) (WorkerInboxes, error) {
	var value WorkerInboxes
	if err := c.get(ctx, c.projectPath("worker-inboxes"), nil, true, &value); err != nil {
		return WorkerInboxes{}, err
	}
	time := func(value string) bool { return value == "" || validJobProgressTime(value) }
	valid := value.ProjectID == c.identity.ProjectID && value.Items != nil
	seen := map[string]bool{}
	for _, item := range value.Items {
		if seen[item.WorkerID] {
			return WorkerInboxes{}, invalidResponse()
		}
		seen[item.WorkerID] = true
		valid = valid && validID(item.WorkerID) && strings.TrimSpace(item.Name) != "" && item.Roles != nil &&
			min(item.Questions, item.Messages, item.Notices, item.ActiveJobs) >= 0 && time(item.WaitingSince) && time(item.JobsMovedAt)
	}
	if !valid {
		return WorkerInboxes{}, invalidResponse()
	}
	return value, nil
}
