package client

import (
	"context"
	"net/http"
	"net/url"
	"slices"

	"github.com/FireController-FireDevOps/FireController/internal/gitref"
	"github.com/FireController-FireDevOps/FireController/internal/workstylemodel"
)

// WorkStyle reads the ways a project can work, the closest one to its settings
// and the one its repository suggests. An empty branch uses the project's own.
func (c *Client) WorkStyle(ctx context.Context, branch string) (workstylemodel.View, error) {
	if branch != "" && !gitref.ValidBranchName(branch) {
		return workstylemodel.View{}, validation()
	}
	var query url.Values
	if branch != "" {
		query = url.Values{"branch": {branch}}
	}
	var out workstylemodel.View
	if err := c.get(ctx, c.projectPath("work-style"), query, true, &out); err != nil {
		return workstylemodel.View{}, err
	}
	if len(out.Styles) != len(workstylemodel.StyleIDs()) || len(out.Amounts) != len(workstylemodel.AmountIDs()) || !slices.Contains(workstylemodel.StyleIDs(), out.Current.Style) || len(out.Basis) != 64 {
		return workstylemodel.View{}, invalidResponse()
	}
	return out, nil
}

// SetWorkStyle saves one way of working: every setting it changes, or none.
func (c *Client) SetWorkStyle(ctx context.Context, key string, request workstylemodel.SetRequest) (workstylemodel.Receipt, error) {
	if !validMutationKey(key) || !request.Valid() {
		return workstylemodel.Receipt{}, mutationValidation()
	}
	var out workstylemodel.Receipt
	if err := c.mutate(ctx, http.MethodPut, c.projectPath("work-style"), key, request, http.StatusOK, &out); err != nil {
		return workstylemodel.Receipt{}, err
	}
	if out.Style != request.Style || out.Changed == nil {
		return workstylemodel.Receipt{}, unknownMutation("invalid_response", "The service returned an invalid receipt; its outcome is unknown.", http.StatusOK)
	}
	return out, nil
}
