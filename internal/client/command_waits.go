package client

import (
	"context"
	"net/http"
	"net/url"

	"github.com/FireController-FireDevOps/FireController/internal/jobblocker"
)

// CommandWait is one command a job waits for on this machine.
type CommandWait struct {
	BlockerID string `json:"blocker_id"`
	CommandID string `json:"command_id"`
}

type CommandWaitPage struct {
	Items     []CommandWait `json:"items"`
	NextAfter string        `json:"next_after,omitempty"`
}

// CommandWaits lists the commands that jobs in this project wait for on host.
func (c *Client) CommandWaits(ctx context.Context, host, after string) (CommandWaitPage, error) {
	if !wakeToken(host, 253) || after != "" && !validID(after) {
		return CommandWaitPage{}, validation()
	}
	query := url.Values{"host": {host}}
	if after != "" {
		query.Set("after", after)
	}
	var page CommandWaitPage
	if err := c.requestBounded(ctx, http.MethodGet, c.projectPath("wake", "commands"), query, true, "", nil, http.StatusOK, false, &page, 64<<10, decodeResponse); err != nil {
		return CommandWaitPage{}, err
	}
	last := after
	for _, item := range page.Items {
		if !validID(item.BlockerID) || item.BlockerID <= last || !jobblocker.ValidCommandID(item.CommandID) {
			return CommandWaitPage{}, invalidResponse()
		}
		last = item.BlockerID
	}
	if page.Items == nil || page.NextAfter != "" && (len(page.Items) == 0 || page.NextAfter != last) {
		return CommandWaitPage{}, invalidResponse()
	}
	return page, nil
}

// ReportCommandEnded says how a waited-for command ended. A nil exit status
// means this machine can't look commands up.
func (c *Client) ReportCommandEnded(ctx context.Context, key, host, blocker string, exitStatus *int) error {
	if !validMutationKey(key) || !validID(blocker) || !wakeToken(host, 253) || exitStatus != nil && (*exitStatus < 0 || *exitStatus > 255) {
		return mutationValidation()
	}
	body := map[string]any{"host": host}
	if exitStatus != nil {
		body["exit_status"] = *exitStatus
	}
	var value WorkerPauseReceipt
	if err := c.mutate(ctx, http.MethodPost, c.projectPath("wake", "commands", blocker, "ended"), key, body, http.StatusOK, &value); err != nil {
		return err
	}
	if value.ID != blocker || value.Outcome != "updated" && value.Outcome != "unchanged" {
		return unknownMutation("invalid_response", "The service returned an invalid command receipt; its outcome is unknown.", http.StatusOK)
	}
	return nil
}
