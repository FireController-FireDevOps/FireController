package client

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptrace"
	"sync/atomic"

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
	// This is a repeatable POST, not a keyed mutation or a read. Once a
	// connection is acquired the request may have reached the service, even
	// if cancellation prevents the response (or write callback) arriving.
	var attempted atomic.Bool
	ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
		GotConn: func(httptrace.GotConnInfo) { attempted.Store(true) },
	})
	if err := c.request(ctx, http.MethodPost, c.projectPath("wake", "computer"), nil, true, "", body, http.StatusOK, false, &out); err != nil {
		return computers.Order{}, computerReportError(err, attempted.Load())
	}
	if !out.Valid() {
		return computers.Order{}, computerReportError(invalidResponse(), true)
	}
	return out, nil
}

// A valid 4xx service refusal is authoritative. For an interrupted or invalid
// reply, advice must not imply that the reading or its answers were not applied.
func computerReportError(err error, attempted bool) error {
	var failure *Error
	if !errors.As(err, &failure) {
		return err
	}
	if failure.Status >= 400 && failure.Status < 500 && failure.Code != "invalid_response" {
		return err
	}
	result := *failure
	result.OutcomeUnknown = attempted
	if attempted {
		result.Message = "The computer report may have been applied, but its reply was not confirmed."
		result.Action = "Send the same reading and answers again when connected; repeated reports are safe and need no idempotency key."
	} else {
		switch failure.Code {
		case "canceled":
			result.Message = "The computer report was canceled before dispatch."
		case "deadline_exceeded":
			result.Message = "The computer report deadline expired before dispatch."
		}
		result.Action = "Check the service and send the reading again when connected."
	}
	return &result
}
