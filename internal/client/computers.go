package client

import (
	"context"
	"encoding/json"
	"net/http"

	"github.com/FireController-FireDevOps/FireController/internal/computers"
)

// ReportComputer sends one reading of the computer the wake helper runs on and
// returns what its chats should be told. Sending a reading twice is harmless.
func (c *Client) ReportComputer(ctx context.Context, report computers.Report) (computers.Order, error) {
	var out computers.Order
	if !report.Valid() {
		return out, validation()
	}
	body, err := json.Marshal(report)
	if err != nil {
		return out, validation()
	}
	if err := c.request(ctx, http.MethodPost, c.projectPath("wake", "computer"), nil, true, "", body, http.StatusOK, false, &out); err != nil {
		return computers.Order{}, err
	}
	if !out.Valid() {
		return computers.Order{}, invalidResponse()
	}
	return out, nil
}
