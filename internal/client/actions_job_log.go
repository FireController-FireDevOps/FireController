package client

import (
	"context"
	"encoding/json"
	"net/http"
	"time"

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
	if !validActionsJobLog(out, c.identity.ProjectID, o) {
		return ActionsJobLog{}, invalidResponse()
	}
	return out, nil
}

func validActionsJobLog(out ActionsJobLog, project string, o ActionsJobLogOptions) bool {
	observed, err := time.Parse(time.RFC3339Nano, out.ObservedAt)
	if out.ProjectID != project || out.JobID != o.JobID || out.RepositoryID <= 0 || !repositoryPattern.MatchString(out.Repository) || err != nil || observed.IsZero() {
		return false
	}
	for _, n := range []*int64{out.TotalBytes, out.TotalLines, out.ResumeOffset, out.NextOffset} {
		if n != nil && *n < 0 {
			return false
		}
	}
	if out.ScannedBytes < 0 || out.ScannedLines < 0 || out.FailureLines != nil && *out.FailureLines < 0 || out.OmittedText < 0 ||
		(o.Offset == nil) != (out.Page == nil) || out.Tail != nil && out.Tail.Offset < 0 {
		return false
	}
	for _, excerpt := range out.Excerpts {
		if excerpt.Offset < 0 {
			return false
		}
	}
	for _, offset := range out.MoreFailures {
		if offset < 0 {
			return false
		}
	}
	if out.Page == nil {
		return out.NextOffset == nil
	}
	// The first complete line can start after the requested byte. Empty
	// pages can still advance past a bounded fragment of an oversized line.
	return out.Page.Offset >= *o.Offset && (out.NextOffset == nil || *out.NextOffset > out.Page.Offset)
}
