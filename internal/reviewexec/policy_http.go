package reviewexec

import (
	"context"
	"errors"
	"net/http"

	"github.com/FireController-FireDevOps/FireController/internal/apiroutes"
	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/reviewtiers"
)

type policyHTTPRequest struct {
	RoundSizeTiers                 *reviewtiers.Table `json:"round_size_tiers,omitempty"`
	RoundDefaults                  *RoundDefaults     `json:"round_defaults,omitempty"`
	ExpectedRevision               *int64             `json:"expected_revision"`
	RequiredChannels               *[]string          `json:"required_channels"`
	PausedChannels                 *[]string          `json:"paused_channels"`
	MaxReviewFiles                 *int64             `json:"max_review_files"`
	BlockReviewsOnIncomingFindings *bool              `json:"block_reviews_on_incoming_findings,omitempty"`
}

type unconfiguredEffectivePolicy struct {
	ProjectID string `json:"project_id"`
	State     string `json:"state"`
}

func (e *Engine) readPolicyHTTP(w http.ResponseWriter, r *http.Request) {
	servePolicyRead(w, r, e.store.Scope, e.ReadPolicy, e.ReadEffectivePolicy)
}

func servePolicyRead(
	w http.ResponseWriter,
	r *http.Request,
	authorize func(*http.Request, string) (core.Scope, error),
	readPolicy func(context.Context, core.Scope) (PolicyRecord, error),
	readEffectivePolicy func(context.Context, core.Scope) (EffectivePolicyRecord, error),
) {
	scope, err := authorize(r, "read")
	if err != nil {
		core.WriteError(w, err)
		return
	}
	query, err := core.QueryKeys(r, "validation_failed", "view")
	if err != nil {
		core.WriteError(w, err)
		return
	}
	if query.Has("view") {
		if query.Get("view") != "effective_round_defaults" {
			core.WriteError(w, invalid())
			return
		}
		record, err := readEffectivePolicy(r.Context(), scope)
		if err != nil {
			var failure *core.Error
			if errors.As(err, &failure) && failure.Status == http.StatusConflict && failure.Code == "reviews_policy_unconfigured" {
				// A project with no review policy is an ordinary Settings state.
				core.WriteJSON(w, http.StatusOK, unconfiguredEffectivePolicy{ProjectID: scope.ProjectID, State: "unconfigured"})
				return
			}
			core.WriteError(w, err)
			return
		}
		core.WriteJSON(w, http.StatusOK, record)
		return
	}
	record, err := readPolicy(r.Context(), scope)
	if err != nil {
		core.WriteError(w, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, record)
}

func (e *Engine) configurePolicyHTTP(w http.ResponseWriter, r *http.Request) {
	scope, err := apiroutes.Authorize(e.store, r)
	if err != nil {
		core.WriteError(w, err)
		return
	}
	if _, err := core.QueryKeys(r, "validation_failed"); err != nil {
		core.WriteError(w, err)
		return
	}
	var wire policyHTTPRequest
	if err := core.ReadJSON(w, r, &wire); err != nil {
		core.WriteError(w, err)
		return
	}
	if wire.ExpectedRevision == nil || wire.RequiredChannels == nil || wire.PausedChannels == nil || wire.MaxReviewFiles == nil {
		core.WriteError(w, invalid())
		return
	}
	key, err := core.IdempotencyKey(r, "idempotency_key_required")
	if err != nil {
		core.WriteError(w, err)
		return
	}
	input := PolicyConfiguration{RoundSizeTiers: wire.RoundSizeTiers, ExpectedRevision: wire.ExpectedRevision, RequiredChannels: *wire.RequiredChannels, PausedChannels: *wire.PausedChannels, MaxReviewFiles: *wire.MaxReviewFiles, RoundDefaults: wire.RoundDefaults, BlockReviewsOnIncomingFindings: wire.BlockReviewsOnIncomingFindings}
	receipt, err := e.ConfigurePolicy(r.Context(), scope, key, input)
	if err != nil {
		core.WriteError(w, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, receipt)
}
