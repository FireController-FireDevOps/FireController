package client

import (
	"context"
	"encoding/json"
	"net/http"

	"github.com/FireController-FireDevOps/FireController/internal/cimodel"
)

type ActionsJobLogOptions struct {
	JobID    int64  `json:"job_id"`
	Offset   *int64 `json:"offset,omitempty"`
	ScanFrom *int64 `json:"scan_from,omitempty"`
}
type ActionsJobLogText = cimodel.ActionsJobLogText
type ActionsJobLog = cimodel.ActionsJobLog

const actionsJobLogBytes = 96 << 10

func ValidateActionsJobLogOptions(o ActionsJobLogOptions) error {
	if o.JobID <= 0 || o.Offset != nil && *o.Offset < 0 || o.ScanFrom != nil && (*o.ScanFrom < 0 || o.Offset != nil) {
		return validation()
	}
	return nil
}

// ActionsJobLog reads one job log of the bound repository as failure excerpts
// (no offset) or one page of whole lines from offset.
func (c *Client) ActionsJobLog(ctx context.Context, o ActionsJobLogOptions) (ActionsJobLog, error) {
	if ValidateActionsJobLogOptions(o) != nil {
		return ActionsJobLog{}, validation()
	}
	body, err := json.Marshal(o)
	if err != nil {
		return ActionsJobLog{}, validation()
	}
	var out ActionsJobLog
	err = c.requestWithTimeout(ctx, http.MethodPost, c.projectPath("reviews", "actions-job-log", "observe"), nil, true, "", body, http.StatusOK, false, &out, actionsJobLogBytes, decodeReviewResponse, nil, ActionsDiagnosticBudget)
	if err != nil {
		return ActionsJobLog{}, actionsDiagnosticFailure(err)
	}
	if out.ProjectID != c.identity.ProjectID || out.JobID != o.JobID || out.TotalBytes < 0 || (o.Offset == nil) != (out.Page == nil) {
		return ActionsJobLog{}, invalidResponse()
	}
	return out, nil
}
