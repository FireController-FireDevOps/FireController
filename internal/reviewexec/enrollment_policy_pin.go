package reviewexec

import (
	"context"
	"database/sql"
	"errors"

	"github.com/FireController-FireDevOps/FireController/internal/core"
	"github.com/FireController-FireDevOps/FireController/internal/reviewtiers"
	"github.com/FireController-FireDevOps/FireController/internal/strictjson"
)

const policyTiersMetadataPrefix = "review-policy-tiers:"

type policyRevisionExtension struct {
	Revision       int64              `json:"revision"`
	RoundSizeTiers *reviewtiers.Table `json:"round_size_tiers,omitempty"`
}

// enrollmentPolicyPin retains the authoritative project policy identity even
// for a historical policy without custom tiers. Zero revision means the
// policy itself is unconfigured, not that a configured policy omitted tiers.
type enrollmentPolicyPin struct {
	project  string
	revision int64
	tiers    *reviewtiers.Table
	fallback RoundDefaults
}

// storeRevisionTiers is called by the existing policy write transaction after
// the expected revision check. A full policy replacement without custom tiers
// clears the extension and keeps the legacy policy row shape unchanged.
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

func decodeEnrollmentPolicyTiers(record PolicyRecord, body string) (*reviewtiers.Table, error) {
	var extension policyRevisionExtension
	unavailable := func() error {
		return automaticProjectStateFailure("storage_unavailable", "Stored project review policy extension is unavailable.", 500)
	}
	if record.Revision < 1 || len(body) > 4096 || strictjson.Decode([]byte(body), &extension) != nil ||
		extension.Revision < 1 || extension.RoundSizeTiers == nil {
		return nil, unavailable()
	}
	if extension.Revision < record.Revision {
		return nil, nil // Older writer left an extension for a superseded revision.
	}
	if extension.Revision != record.Revision || record.Policy.RoundDefaults != nil {
		return nil, unavailable()
	}
	return extension.RoundSizeTiers, nil
}

func readEnrollmentPolicyPin(ctx context.Context, tx *sql.Tx, project string) (enrollmentPolicyPin, error) {
	record, err := readPolicy(ctx, tx, project)
	if err != nil {
		var failure *core.Error
		if errors.As(err, &failure) && failure.Code == "reviews_policy_unconfigured" {
			return enrollmentPolicyPin{project: project, fallback: legacyEnrollmentDefaults()}, nil
		}
		return enrollmentPolicyPin{}, err
	}
	pin := enrollmentPolicyPin{project: record.ProjectID, revision: record.Revision, fallback: legacyEnrollmentDefaults()}
	if record.Policy.RoundDefaults != nil {
		pin.fallback = *record.Policy.RoundDefaults
	}
	var body string
	err = tx.QueryRowContext(ctx, `SELECT CASE WHEN typeof(value)='text' AND length(CAST(value AS BLOB))<=4096 THEN value ELSE '' END FROM metadata WHERE key=?`,
		policyTiersMetadataPrefix+record.ProjectID).Scan(&body)
	if errors.Is(err, sql.ErrNoRows) {
		return pin, nil
	}
	if err != nil {
		return enrollmentPolicyPin{}, err
	}
	pin.tiers, err = decodeEnrollmentPolicyTiers(record, body)
	if err != nil {
		return enrollmentPolicyPin{}, err
	}
	return pin, nil
}

// selectPinnedEnrollmentTier is advisory; no configured rounds or defaults
// change until a later caller intentionally consumes a selected tier. Both
// reads share the caller's transaction and project; no display-size fallback.
func selectPinnedEnrollmentTier(ctx context.Context, tx *sql.Tx, comparison enrollmentSizePin) (enrollmentPolicyPin, *reviewtiers.Tier, error) {
	pin, err := readEnrollmentPolicyPin(ctx, tx, comparison.project)
	if err != nil || pin.tiers == nil {
		return pin, nil, err
	}
	files := retainedEnrollmentFileCount(ctx, tx, comparison)
	return pin, matchingEnrollmentTier(pin.tiers, files), nil
}

func matchingEnrollmentTier(tiers *reviewtiers.Table, files int64) *reviewtiers.Tier {
	if tiers == nil || files < 1 || files > 100 {
		return nil
	}
	for _, tier := range tiers {
		if files <= tier.MaxFiles {
			return &tier
		}
	}
	return nil
}
