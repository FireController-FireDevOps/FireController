package reviewexec

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"github.com/FireController-FireDevOps/FireController/internal/reviewtiers"
	"math"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/strictjson"
)

// PolicyConfiguration is an explicit project preference, not a provider quota.
// A zero MaxReviewFiles adds no project ceiling and asserts no provider limit.
type PolicyConfiguration struct {
	RoundSizeTiers                 *reviewtiers.Table `json:"round_size_tiers,omitempty"`
	ExpectedRevision               *int64             `json:"expected_revision"`
	RequiredChannels               []string           `json:"required_channels"`
	MaxReviewFiles                 int64              `json:"max_review_files"`
	RoundDefaults                  *RoundDefaults     `json:"round_defaults,omitempty"`
	BlockReviewsOnIncomingFindings bool               `json:"block_reviews_on_incoming_findings,omitempty"`
}

// Policy omits the previous-revision assertion from the current stored values.
type Policy struct {
	RequiredChannels               []string       `json:"required_channels"`
	MaxReviewFiles                 int64          `json:"max_review_files"`
	RoundDefaults                  *RoundDefaults `json:"round_defaults,omitempty"`
	BlockReviewsOnIncomingFindings bool           `json:"block_reviews_on_incoming_findings,omitempty"`
}

type PolicyRecord struct {
	ProjectID  string `json:"project_id"`
	Revision   int64  `json:"revision"`
	ActorID    string `json:"actor_id"`
	RecordedAt string `json:"recorded_at"`
	Policy     Policy `json:"policy"`
}

func validPolicy(policy Policy) bool {
	if policy.RequiredChannels == nil || len(policy.RequiredChannels) < 1 || len(policy.RequiredChannels) > 2 || policy.MaxReviewFiles < 0 || policy.MaxReviewFiles > 100000 {
		return false
	}
	seen := map[string]bool{}
	for _, channel := range policy.RequiredChannels {
		if !validChannel(channel) || seen[channel] {
			return false
		}
		seen[channel] = true
	}
	return validRoundDefaults(policy.RoundDefaults)
}

func clonePolicyConfiguration(value PolicyConfiguration) PolicyConfiguration {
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
	return value
}

// ConfigurePolicy stores one immutable writer-attributed revision. It
// performs no admission, provider observation, execution or policy assessment.
func (e *Engine) ConfigurePolicy(ctx context.Context, scope core.Scope, key string, input PolicyConfiguration) (json.RawMessage, error) {
	input, policy, err := checkedPolicy(scope, input)
	if err != nil {
		return nil, err
	}
	return e.store.Mutate(ctx, scope, core.Mutation{Operation: "reviews.policy.configure", Target: "policy", Key: key, Request: input}, func(ctx context.Context, tx *sql.Tx) (any, error) {
		return configurePolicyTx(ctx, tx, scope, input, policy)
	})
}

func checkedPolicy(scope core.Scope, input PolicyConfiguration) (PolicyConfiguration, Policy, error) {
	// Bound collection copying even for trusted direct callers.
	if len(input.RequiredChannels) > 2 {
		return input, Policy{}, invalid()
	}
	input = clonePolicyConfiguration(input)
	if !reviewtiers.Valid(input.RoundSizeTiers) || input.RoundSizeTiers != nil && input.RoundDefaults != nil {
		return input, Policy{}, invalid()
	}
	if input.RoundSizeTiers != nil {
		copy := *input.RoundSizeTiers
		input.RoundSizeTiers = &copy
	}
	policy := Policy{RequiredChannels: input.RequiredChannels, MaxReviewFiles: input.MaxReviewFiles, RoundDefaults: input.RoundDefaults, BlockReviewsOnIncomingFindings: input.BlockReviewsOnIncomingFindings}
	if !identifier.MatchString(scope.ProjectID) || input.ExpectedRevision == nil || *input.ExpectedRevision < 0 || *input.ExpectedRevision == math.MaxInt64 || !validPolicy(policy) {
		return input, policy, invalid()
	}
	return input, policy, nil
}

func configurePolicyTx(ctx context.Context, tx *sql.Tx, scope core.Scope, input PolicyConfiguration, policy Policy) (Receipt, error) {
	var revision int64
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(revision),0) FROM review_policy_config WHERE project_id=?`, scope.ProjectID).Scan(&revision); err != nil {
		return Receipt{}, err
	}
	if revision != *input.ExpectedRevision || revision == math.MaxInt64 {
		return Receipt{}, conflict()
	}
	revision++
	if _, err := tx.ExecContext(ctx, `INSERT INTO review_policy_config(project_id,revision,body_json,actor_id,created_at) VALUES(?,?,?,?,?)`, scope.ProjectID, revision, encoded(policy), scope.PrincipalID, stamp()); err != nil {
		return Receipt{}, err
	}
	if err := storeRevisionTiers(ctx, tx, scope.ProjectID, revision, input.RoundSizeTiers); err != nil {
		return Receipt{}, err
	}
	if err := core.AppendEvent(ctx, tx, scope, "reviews.policy_configured", scope.ProjectID, revision, struct {
		Revision int64 `json:"revision"`
	}{revision}); err != nil {
		return Receipt{}, err
	}
	return Receipt{ID: scope.ProjectID, State: "policy_configured", Revision: revision}, nil
}

func readPolicy(ctx context.Context, tx *sql.Tx, project string) (PolicyRecord, error) {
	var record PolicyRecord
	var body string
	var bodyValue, revisionValue any
	err := tx.QueryRowContext(ctx, `SELECT project_id,revision,actor_id,created_at,body_json FROM review_policy_config WHERE project_id=? ORDER BY revision DESC LIMIT 1`, project).Scan(&record.ProjectID, &revisionValue, &record.ActorID, &record.RecordedAt, &bodyValue)
	if errors.Is(err, sql.ErrNoRows) {
		return PolicyRecord{}, core.Fail("reviews_policy_unconfigured", "Configure explicit project review requirements before assessing policy.", 409)
	}
	if err != nil {
		return PolicyRecord{}, err
	}
	var validBody, validRevision bool
	body, validBody = bodyValue.(string)
	record.Revision, validRevision = revisionValue.(int64)
	if !validBody || !validRevision || record.Revision < 1 || len(body) > 1024 || strictjson.Decode([]byte(body), &record.Policy) != nil {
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

type policyRevisionExtension struct {
	Revision       int64              `json:"revision"`
	RoundSizeTiers *reviewtiers.Table `json:"round_size_tiers,omitempty"`
}

// The authoritative policy row and this optional extension are written in
// the same transaction. Keep the old strict policy row shape and audit
// stream unchanged. A rollback-era writer can replace the policy; an older
// extension then has no authority over the newer policy revision.
const policyTiersMetadataPrefix = "review-policy-tiers:"

func storeRevisionTiers(ctx context.Context, tx *sql.Tx, project string, revision int64, tiers *reviewtiers.Table) error {
	key := policyTiersMetadataPrefix + project
	if tiers == nil {
		_, err := tx.ExecContext(ctx, `DELETE FROM metadata WHERE key=?`, key)
		return err
	}
	body := encoded(policyRevisionExtension{Revision: revision, RoundSizeTiers: tiers})
	_, err := tx.ExecContext(ctx, `INSERT INTO metadata(key,value) VALUES(?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value`, key, body)
	return err
}

func readRevisionTiers(ctx context.Context, tx *sql.Tx, record PolicyRecord) (*reviewtiers.Table, error) {
	var body string
	err := tx.QueryRowContext(ctx, `SELECT CASE WHEN length(CAST(value AS BLOB))<=4096 THEN value ELSE '' END FROM metadata WHERE key=?`,
		policyTiersMetadataPrefix+record.ProjectID).Scan(&body)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var extension policyRevisionExtension
	invalidExtension := func() error {
		return automaticProjectStateFailure("storage_unavailable", "Stored project review policy extension is unavailable.", 500)
	}
	if strictjson.Decode([]byte(body), &extension) != nil || extension.Revision < 1 || extension.RoundSizeTiers == nil {
		return nil, invalidExtension()
	}
	if extension.Revision < record.Revision {
		return nil, nil
	}
	if extension.Revision != record.Revision || record.Policy.RoundDefaults != nil {
		return nil, invalidExtension()
	}
	return extension.RoundSizeTiers, nil
}

type EffectivePolicyRecord struct {
	PolicyRecord
	RoundSizeTiers         *reviewtiers.Table     `json:"round_size_tiers,omitempty"`
	EffectiveRoundDefaults EffectiveRoundDefaults `json:"effective_round_defaults"`
}

type EffectiveRoundDefaults struct {
	Mode     string             `json:"mode"`
	Tiers    *reviewtiers.Table `json:"tiers,omitempty"`
	Fallback RoundDefaults      `json:"fallback"`
}

func (e *Engine) ReadEffectivePolicy(ctx context.Context, scope core.Scope) (EffectivePolicyRecord, error) {
	if !identifier.MatchString(scope.ProjectID) {
		return EffectivePolicyRecord{}, invalid()
	}
	var out EffectivePolicyRecord
	err := e.store.Read(ctx, scope, func(ctx context.Context, tx *sql.Tx) error {
		record, err := readPolicy(ctx, tx, scope.ProjectID)
		if err != nil {
			return err
		}
		out.PolicyRecord = record
		out.RoundSizeTiers, err = readRevisionTiers(ctx, tx, record)
		if err != nil {
			return err
		}
		out.EffectiveRoundDefaults = effectiveRoundDefaults(record.Policy.RoundDefaults, out.RoundSizeTiers)
		return nil
	})
	return out, err
}

func effectiveRoundDefaults(fixed *RoundDefaults, custom *reviewtiers.Table) EffectiveRoundDefaults {
	if fixed != nil {
		return EffectiveRoundDefaults{Mode: "fixed", Fallback: *fixed}
	}
	if custom != nil {
		return EffectiveRoundDefaults{Mode: "project_tiers", Tiers: custom, Fallback: legacyEnrollmentDefaults()}
	}
	table := reviewtiers.BuiltIn()
	return EffectiveRoundDefaults{Mode: "product_tiers", Tiers: &table, Fallback: legacyEnrollmentDefaults()}
}
