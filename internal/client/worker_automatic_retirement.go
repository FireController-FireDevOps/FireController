package client

import (
	"context"
	"net/http"
	"net/url"
	"strings"

	"github.com/FireController-FireDevOps/FireController/internal/workerspawn"
)

type TemporaryWorkerClaim struct {
	Host       string `json:"host"`
	Target     string `json:"target"`
	Generation int64  `json:"generation"`
}

type TemporaryWorkerCandidate struct {
	WorkerID string `json:"worker_id"`
	TemporaryWorkerClaim
}

func validTemporaryWorkerClaim(claim TemporaryWorkerClaim) bool {
	return workerspawn.Token(claim.Host, 253) && workerspawn.ValidChatID(claim.Target) && claim.Generation > 0
}

func (c *Client) TemporaryWorkerCandidates(ctx context.Context, host, cursor string) (Page[TemporaryWorkerCandidate], error) {
	var page Page[TemporaryWorkerCandidate]
	if !workerspawn.Token(host, 253) || cursor != "" && !validOpaqueCursor(cursor) {
		return page, validation()
	}
	query := url.Values{"host": {host}}
	if cursor != "" {
		query.Set("cursor", cursor)
	}
	if err := c.requestBounded(ctx, http.MethodGet, c.projectPath("wake", "temporary-workers"), query, true, "", nil, 200, false, &page, 64<<10, decodeResponse); err != nil {
		return page, err
	}
	if page.Items == nil || len(page.Items) > 50 || page.HasMore != (page.Cursor != "") ||
		page.HasMore && (len(page.Items) != 50 || !validOpaqueCursor(page.Cursor) || page.Cursor == cursor) {
		return Page[TemporaryWorkerCandidate]{}, invalidResponse()
	}
	last := ""
	for _, item := range page.Items {
		if !validID(item.WorkerID) || item.WorkerID <= last || !validTemporaryWorkerClaim(item.TemporaryWorkerClaim) || !strings.EqualFold(item.Host, host) {
			return Page[TemporaryWorkerCandidate]{}, invalidResponse()
		}
		last = item.WorkerID
	}
	return page, nil
}

func (c *Client) RetireIdleWorkerOnHost(ctx context.Context, key string, candidate TemporaryWorkerCandidate) (bool, error) {
	if !validID(candidate.WorkerID) || !validMutationKey(key) || !validTemporaryWorkerClaim(candidate.TemporaryWorkerClaim) {
		return false, mutationValidation()
	}
	var result struct {
		Retired bool `json:"retired"`
	}
	err := c.mutate(ctx, http.MethodPost, c.projectPath("wake", "temporary-workers", candidate.WorkerID, "retire"), key, candidate.TemporaryWorkerClaim, 200, &result)
	return result.Retired, err
}
