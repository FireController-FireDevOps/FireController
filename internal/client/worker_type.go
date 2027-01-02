package client

import (
	"context"
	"net/http"

	"github.com/FireController-FireDevOps/FireController/internal/workermodel"
)

type SetWorkerTypeRequest struct {
	WorkerType         string `json:"worker_type"`
	ExpectedWorkerType string `json:"expected_worker_type"`
}

type WorkerTypeReceipt struct {
	ID         string `json:"id"`
	WorkerType string `json:"worker_type"`
}

func ValidateSetWorkerType(r SetWorkerTypeRequest) error {
	if !workermodel.ValidType(r.WorkerType) || r.ExpectedWorkerType != "" && !workermodel.ValidType(r.ExpectedWorkerType) {
		return mutationValidation()
	}
	return nil
}

func (c *Client) SetWorkerType(ctx context.Context, key, worker string, request SetWorkerTypeRequest) (WorkerTypeReceipt, error) {
	var result WorkerTypeReceipt
	if !validID(worker) || !validMutationKey(key) || ValidateSetWorkerType(request) != nil {
		return result, mutationValidation()
	}
	if err := c.mutate(ctx, http.MethodPost, c.projectPath("workers", worker, "type"), key, request, 200, &result); err != nil {
		return result, err
	}
	if result.ID != worker || result.WorkerType != request.WorkerType {
		return WorkerTypeReceipt{}, unknownMutation("invalid_response", "The worker type receipt was invalid. Retain the original request and key.", 200)
	}
	return result, nil
}
