package reviewexec

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"math"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/reviewtiers"
	"github.com/FireController-FireDevOps/FireController/internal/strictjson"
)

// PolicyConfiguration is an explicit project preference, not a provider quota.
// A zero MaxReviewFiles adds no project ceiling and asserts no provider limit.
type PolicyConfiguration struct {
	RoundSizeTiers                 *reviewtiers.Table `json:"round_size_tiers,omitempty"`
	RoundDefaults                  *RoundDefaults     `json:"round_defaults,omitempty"`
	ExpectedRevision               *int64             `json:"expected_revision"`
	RequiredChannels               []string           `json:"required_channels"`
	PausedChannels                 []string           `json:"paused_channels"`
	MaxReviewFiles                 int64              `json:"max_review_files"`
	BlockReviewsOnIncomingFindings *bool              `json:"block_reviews_on_incoming_findings,omitempty"`
}

// Policy omits the previous-revision assertion from the current stored values.
type Policy struct {
	RoundDefaults                  *RoundDefaults `json:"round_defaults,omitempty"`
	RequiredChannels               []string       `json:"required_channels"`
	PausedChannels                 []string       `json:"paused_channels"`
	MaxReviewFiles                 int64          `json:"max_review_files"`
	BlockReviewsOnIncomingFindings *bool          `json:"block_reviews_on_incoming_findings,omitempty"`
}

type PolicyRecord struct {
	ProjectID  string `json:"project_id"`
	Revision   int64  `json:"revision"`
	ActorID    string `json:"actor_id"`
	RecordedAt string `json:"recorded_at"`
	Policy     Policy `json:"policy"`
}

func validPolicy(policy Policy) bool {
	if policy.RequiredChannels == nil || len(policy.RequiredChannels) < 1 || len(policy.RequiredChannels) > 2 || policy.PausedChannels == nil || len(policy.PausedChannels) > 2 || policy.MaxReviewFiles < 0 || policy.MaxReviewFiles > 100000 {
		return false
	}
	for _, channels := range [][]string{policy.RequiredChannels, policy.PausedChannels} {
		seen := map[string]bool{}
		for _, channel := range channels {
			if !validChannel(channel) || seen[channel] {
				return false
			}
			seen[channel] = true
		}
	}
	return validRoundDefaults(policy.RoundDefaults)
}

func clonePolicyConfiguration(value PolicyConfiguration) PolicyConfiguration {
	if value.RoundSizeTiers != nil {
		tiers := *value.RoundSizeTiers
		value.RoundSizeTiers = &tiers
	}
	if value.BlockReviewsOnIncomingFindings != nil {
		block := *value.BlockReviewsOnIncomingFindings
		value.BlockReviewsOnIncomingFindings = &block
	}
	if value.RoundDefaults != nil {
		defaults := *value.RoundDefaults
		value.RoundDefaults = &defaults
	}
	if value.ExpectedRevision != nil {
		revision := *value.ExpectedRevision
		value.ExpectedRevision = &revision
	}
	if value.RequiredChannels != nil {
		channels := make([]string, len(value.RequiredChannels))
		copy(channels, value.RequiredChannels)
		value.RequiredChannels = channels
	}
	if value.PausedChannels != nil {
		channels := make([]string, len(value.PausedChannels))
		copy(channels, value.PausedChannels)
		value.PausedChannels = channels
	}
	return value
}

// ConfigurePolicy stores one immutable administrator-attributed revision. It
// performs no admission, provider observation, execution or policy assessment.
func (e *Engine) ConfigurePolicy(ctx context.Context, scope core.Scope, key string, input PolicyConfiguration) (json.RawMessage, error) {
	scope = scope.RequireAdministration()
	// Bound collection copying even for trusted direct callers.
	if len(input.RequiredChannels) > 2 || len(input.PausedChannels) > 2 {
		return nil, invalid()
	}
	input = clonePolicyConfiguration(input)
	if !reviewtiers.Valid(input.RoundSizeTiers) || input.RoundSizeTiers != nil && input.RoundDefaults != nil {
		return nil, invalid()
	}
	policy := Policy{RequiredChannels: input.RequiredChannels, PausedChannels: input.PausedChannels, MaxReviewFiles: input.MaxReviewFiles, RoundDefaults: input.RoundDefaults, BlockReviewsOnIncomingFindings: input.BlockReviewsOnIncomingFindings}
	if !identifier.MatchString(scope.ProjectID) || input.ExpectedRevision == nil || *input.ExpectedRevision < 0 || *input.ExpectedRevision == math.MaxInt64 || !validPolicy(policy) {
		return nil, invalid()
	}
	return e.store.Mutate(ctx, scope, core.Mutation{Operation: "reviews.policy.configure", Target: "policy", Key: key, Request: input}, func(ctx context.Context, tx *sql.Tx) (any, error) {
		var revision int64
		if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(revision),0) FROM review_policy_config WHERE project_id=?`, scope.ProjectID).Scan(&revision); err != nil {
			return nil, err
		}
		if revision != *input.ExpectedRevision || revision == math.MaxInt64 {
			return nil, conflict()
		}
		revision++
		if _, err := tx.ExecContext(ctx, `INSERT INTO review_policy_config(project_id,revision,body_json,actor_id,created_at) VALUES(?,?,?,?,?)`, scope.ProjectID, revision, encoded(policy), scope.PrincipalID, stamp()); err != nil {
			return nil, err
		}
		if err := storeRevisionTiers(ctx, tx, scope.ProjectID, revision, input.RoundSizeTiers); err != nil {
			return nil, err
		}
		if err := core.AppendEvent(ctx, tx, scope, "reviews.policy_configured", scope.ProjectID, revision, struct {
			Revision int64 `json:"revision"`
		}{revision}); err != nil {
			return nil, err
		}
		return Receipt{ID: scope.ProjectID, State: "policy_configured", Revision: revision}, nil
	})
}

func readPolicy(ctx context.Context, tx *sql.Tx, project string) (PolicyRecord, error) {
	var record PolicyRecord
	var body string
	err := tx.QueryRowContext(ctx, `SELECT project_id,revision,actor_id,created_at,body_json FROM review_policy_config WHERE project_id=? ORDER BY revision DESC LIMIT 1`, project).Scan(&record.ProjectID, &record.Revision, &record.ActorID, &record.RecordedAt, &body)
	if errors.Is(err, sql.ErrNoRows) {
		return PolicyRecord{}, core.Fail("reviews_policy_unconfigured", "Configure explicit project review requirements before assessing policy.", 409)
	}
	if err != nil {
		return PolicyRecord{}, err
	}
	if len(body) > 1024 || strictjson.Decode([]byte(body), &record.Policy) != nil || !validPolicy(record.Policy) {
		return PolicyRecord{}, automaticProjectStateFailure("storage_unavailable", "Stored project review policy is unavailable.", 500)
	}
	return record, nil
}

func (e *Engine) ReadPolicy(ctx context.Context, scope core.Scope) (PolicyRecord, error) {
	if !identifier.MatchString(scope.ProjectID) {
		return PolicyRecord{}, invalid()
	}
	var record PolicyRecord
	err := e.store.Read(ctx, scope, func(ctx context.Context, tx *sql.Tx) error {
		var err error
		record, err = readPolicy(ctx, tx, scope.ProjectID)
		return err
	})
	if err != nil {
		return PolicyRecord{}, err
	}
	return record, nil
}

type EffectivePolicyRecord struct {
	PolicyRecord
	RoundSizeTiers         *reviewtiers.Table     `json:"round_size_tiers,omitempty"`
	EffectiveRoundDefaults EffectiveRoundDefaults `json:"effective_round_defaults"`
}

func (e *Engine) ReadEffectivePolicy(ctx context.Context, scope core.Scope) (EffectivePolicyRecord, error) {
	if !identifier.MatchString(scope.ProjectID) {
		return EffectivePolicyRecord{}, invalid()
	}
	var result EffectivePolicyRecord
	err := e.store.Read(ctx, scope, func(ctx context.Context, tx *sql.Tx) error {
		record, err := readPolicy(ctx, tx, scope.ProjectID)
		if err != nil {
			return err
		}
		pin, err := readEnrollmentPolicyPin(ctx, tx, scope.ProjectID)
		if err != nil {
			return err
		}
		mode := "legacy"
		if record.Policy.RoundDefaults != nil {
			mode = "fixed"
		}
		if pin.tiers != nil {
			mode = "project_tiers"
		}
		result = EffectivePolicyRecord{PolicyRecord: record, RoundSizeTiers: pin.tiers, EffectiveRoundDefaults: EffectiveRoundDefaults{Mode: mode, Fallback: pin.fallback, Tiers: pin.tiers}}
		return nil
	})
	if err != nil {
		return EffectivePolicyRecord{}, err
	}
	return result, nil
}
