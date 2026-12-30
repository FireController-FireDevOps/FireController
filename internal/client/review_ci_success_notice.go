package client

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"strconv"
)

// CISuccessNoticeTTLSeconds bounds a default success notice. It outlasts any
// real CI job; the server rejects more than a day.
const CISuccessNoticeTTLSeconds = 6 * 60 * 60

// CISuccessNotice reports the durable success notice a return-on-start wait
// enrolled for its running named job. The Controller sends the enrolling
// worker one notice when that exact job succeeds; failure sends nothing.
type CISuccessNotice struct {
	State     string `json:"state"` // enrolled or unavailable
	WatchID   string `json:"watch_id,omitempty"`
	ExpiresAt string `json:"expires_at,omitempty"`
	Reason    string `json:"reason,omitempty"`
}

type namedCIWatchRequest struct {
	NotifyOnSuccess bool   `json:"notify_on_success"`
	PullNumber      int64  `json:"pull_number"`
	HeadSHA         string `json:"head_sha"`
	BaseSHA         string `json:"base_sha"`
	WorkflowID      int64  `json:"workflow_id"`
	JobName         string `json:"job_name"`
	TTLSeconds      int64  `json:"ttl_seconds"`
}

// EnrollCISuccessNotices is on by default for return-on-start waits: each
// target whose selected job was observed running gets a durable success
// notice. A refusal is reported per target and never changes the CI result.
func (c *Client) EnrollCISuccessNotices(ctx context.Context, pins []CIWatchTarget, out *CIWatchOutput) {
	for i := range out.Targets {
		item := &out.Targets[i]
		if i >= len(pins) || pins[i].MainJob == nil || !pins[i].MainJob.ReturnOnStart || item.MainJob == nil ||
			item.MainJob.Status != "running" || item.State != "pending" || item.PullNumber != pins[i].PullNumber {
			continue
		}
		base := item.BaseSHA
		if base == "" {
			base = item.ObservedBaseSHA
		}
		if !controlHex(item.HeadSHA, 40) || !controlHex(base, 40) {
			item.SuccessNotice = &CISuccessNotice{State: "unavailable", Reason: "comparison_unpinned"}
			continue
		}
		request := namedCIWatchRequest{NotifyOnSuccess: true, PullNumber: item.PullNumber, HeadSHA: item.HeadSHA, BaseSHA: base,
			WorkflowID: pins[i].MainJob.WorkflowID, JobName: pins[i].MainJob.Name, TTLSeconds: CISuccessNoticeTTLSeconds}
		// One key per exact comparison and job, so a repeated wait replays
		// the same enrollment instead of creating another notice.
		sum := sha256.Sum256([]byte(strconv.FormatInt(request.PullNumber, 10) + "\x00" + request.HeadSHA + "\x00" + request.BaseSHA +
			"\x00" + strconv.FormatInt(request.WorkflowID, 10) + "\x00" + request.JobName))
		var receipt struct {
			ID        string `json:"id"`
			ExpiresAt string `json:"expires_at"`
		}
		err := c.mutate(ctx, http.MethodPost, c.projectPath("reviews", "ci", "named-watch"), "ci-success-"+hex.EncodeToString(sum[:20]), request, http.StatusAccepted, &receipt)
		var failure *Error
		switch {
		case err == nil && validID(receipt.ID) && controlTime(receipt.ExpiresAt):
			item.SuccessNotice = &CISuccessNotice{State: "enrolled", WatchID: receipt.ID, ExpiresAt: receipt.ExpiresAt}
		case errors.As(err, &failure) && validExecutionIdentifier(failure.Code):
			item.SuccessNotice = &CISuccessNotice{State: "unavailable", Reason: failure.Code}
		default:
			item.SuccessNotice = &CISuccessNotice{State: "unavailable", Reason: "invalid_response"}
		}
	}
}
