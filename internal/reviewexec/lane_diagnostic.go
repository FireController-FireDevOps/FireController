package reviewexec

import (
	"context"
	"database/sql"
	"errors"
	"slices"

	"github.com/benhook1013/FireController/internal/core"
)

// LanePendingSelection exposes retained pre-child selection facts, not a review run.
type LanePendingSelection struct {
	ID        string `json:"id"`
	State     string `json:"state"`
	CreatedAt string `json:"created_at"`
	UpdatedAt string `json:"updated_at"`
}

// LaneDiagnostic reports local policy against explicitly retained source facts.
// It is not an admission preview: source freshness, automatic-intent ownership,
// provider capacity and dispatch authorization still require normal selection.
type LaneDiagnostic struct {
	PendingSelection            *LanePendingSelection     `json:"pending_selection,omitempty"`
	ProjectID                   string                    `json:"project_id"`
	Channel                     string                    `json:"channel"`
	ConfigurationRevision       int64                     `json:"configuration_revision"`
	EvaluatedAt                 string                    `json:"evaluated_at"`
	Scope                       string                    `json:"scope"`
	SourceConfigurationRevision int64                     `json:"source_configuration_revision"`
	SourceCheckedAt             string                    `json:"source_checked_at,omitempty"`
	SourceComplete              bool                      `json:"source_complete"`
	SourceReason                string                    `json:"source_reason"`
	LaneReason                  string                    `json:"lane_reason"`
	Candidates                  []LaneCandidateDiagnostic `json:"candidates"`
}

type LaneCandidateDiagnostic struct {
	PullNumber         int64  `json:"pull_number"`
	HeadSHA            string `json:"head_sha,omitempty"`
	SourceObservedAt   string `json:"source_observed_at,omitempty"`
	ParentPullNumber   int64  `json:"parent_pull_number"`
	LocalState         string `json:"local_state"`
	LocalReason        string `json:"local_reason"`
	BlockingPullNumber int64  `json:"blocking_pull_number"`
	BlockingReason     string `json:"blocking_reason"`
	// Selection is present only when the caller opted in with
	// include_selection=true, so clients that decode strictly keep the
	// original shape. It mirrors the browser front: automatic, retained or
	// manual for a locally ready candidate, omitted otherwise or when a pending
	// operation already explains the lane.
	Selection string `json:"selection,omitempty"`
}

func (e *Engine) ReadLaneDiagnostic(ctx context.Context, scope core.Scope, channel string) (LaneDiagnostic, error) {
	if !validChannel(channel) {
		return LaneDiagnostic{}, invalid()
	}
	out := LaneDiagnostic{ProjectID: scope.ProjectID, Channel: channel, Scope: "retained_source_local_policy", Candidates: []LaneCandidateDiagnostic{}}
	err := e.store.Read(ctx, scope, func(ctx context.Context, tx *sql.Tx) error {
		c, revision, err := readConfiguration(ctx, tx, scope.ProjectID)
		if err != nil {
			return err
		}
		out.ConfigurationRevision, out.EvaluatedAt = revision, stamp()
		if channel == "hosted" {
			var id string
			err := tx.QueryRowContext(ctx, `SELECT id FROM review_selections WHERE project_id=? AND channel=? AND state IN ('queued','selecting')`, scope.ProjectID, channel).Scan(&id)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return err
			}
			if err == nil {
				selection, err := readRun(ctx, tx, scope.ProjectID, id)
				if err != nil {
					return err
				}
				out.PendingSelection = &LanePendingSelection{ID: selection.ID, State: selection.State, CreatedAt: selection.CreatedAt, UpdatedAt: selection.UpdatedAt}
			}
		}
		if c.Paused {
			out.LaneReason = "reviews_paused"
		} else if !slices.Contains(c.Channels, channel) {
			out.LaneReason = "review_not_configured"
		}
		// Integrated policy has no per-channel pause field; execution and PR
		// scheduling own those controls. Preserve the configured-policy read.
		policy, err := readPolicy(ctx, tx, scope.ProjectID)
		if err != nil {
			return err
		}
		frame, found, err := readFrontFrame(ctx, tx, scope.ProjectID, channel)
		if err != nil {
			return err
		}
		var repository int64
		if err = tx.QueryRowContext(ctx, `SELECT github_repository_id FROM projects WHERE id=?`, scope.ProjectID).Scan(&repository); err != nil {
			return err
		}
		out.SourceReason = "source_unavailable"
		if found {
			if (frame.repository != repository || frame.sourceReason == "repository_changed") && out.LaneReason == "" {
				out.LaneReason = "repository_changed"
			}
			out.SourceConfigurationRevision, out.SourceCheckedAt = frame.configuration, frame.checkedAt
			out.SourceReason = frame.sourceReason
			switch {
			case frame.configuration != revision:
				out.SourceReason = "configuration_changed"
			case frame.repository != repository:
				out.SourceReason = "repository_changed"
			}
		}
		usable := found && frame.configuration == revision && frame.repository == repository
		out.SourceComplete = usable && frame.complete
		plans := frame.plans()
		byNumber := map[int64]*SourcePlan{}
		if usable {
			for i := range plans {
				byNumber[plans[i].Pull.Number] = &plans[i]
			}
		}
		// An empty selection identity deliberately does not impersonate an automatic
		// intent. This diagnostic describes local evidence/dependency facts only.
		r := Run{ProjectID: scope.ProjectID, Channel: channel}
		blockIncoming := policy.Policy.BlockReviewsOnIncomingFindings != nil && *policy.Policy.BlockReviewsOnIncomingFindings
		evaluated := make(map[int64]evaluatedFront, len(byNumber))
		evaluate := func(plan *SourcePlan) (evaluatedFront, error) {
			number := plan.Pull.Number
			if result, ok := evaluated[number]; ok {
				return result, nil
			}
			result, err := e.evaluateFrontPlan(ctx, tx, r, repository, plan, blockIncoming)
			if err == nil {
				evaluated[number] = result
			}
			return result, err
		}
		for _, number := range c.Queue {
			item := LaneCandidateDiagnostic{PullNumber: number, LocalState: "unknown", LocalReason: "source_not_observed"}
			if plan := byNumber[number]; plan != nil {
				item.HeadSHA, item.SourceObservedAt, item.ParentPullNumber = plan.Pull.HeadSHA, plan.ObservedAt, plan.ParentPullNumber
				state, err := evaluate(plan)
				if err != nil {
					return err
				}
				item.LocalState, item.LocalReason = state.state, state.reason
				if globalFrontHold(state.reason) && out.LaneReason == "" {
					out.LaneReason = state.reason
				}
				if item.LocalState == "ready" {
					item.LocalState = "locally_ready"
				}
				if state.state == "ready" {
					seen := map[int64]bool{number: true}
					for parentNumber, parentSHA := plan.ParentPullNumber, plan.ParentSHA; parentNumber != 0; {
						parent := byNumber[parentNumber]
						blocked := ""
						switch {
						case seen[parentNumber]:
							blocked = "parent_cycle"
						case parent == nil:
							blocked = "parent_unavailable"
						case parent.Pull.HeadSHA != parentSHA:
							blocked = "parent_moved"
						}
						if blocked == "" {
							prior, err := evaluate(parent)
							if err != nil {
								return err
							}
							if prior.state != "complete" {
								blocked = "parent_not_complete"
							}
						}
						if blocked != "" {
							item.LocalState, item.LocalReason = "held", "predecessor_unfinished"
							item.BlockingPullNumber, item.BlockingReason = parentNumber, blocked
							break
						}
						seen[parentNumber] = true
						parentNumber, parentSHA = parent.ParentPullNumber, parent.ParentSHA
					}
				}
			}
			out.Candidates = append(out.Candidates, item)
		}

		return nil
	})
	if err != nil {
		return LaneDiagnostic{}, err
	}
	return out, nil
}
